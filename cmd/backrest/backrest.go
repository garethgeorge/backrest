package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/garethgeorge/backrest/gen/go/v1/v1connect"
	"github.com/garethgeorge/backrest/gen/go/v1sync/v1syncconnect"
	"github.com/garethgeorge/backrest/internal/api"
	"github.com/garethgeorge/backrest/internal/api/health"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/auth"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/docker"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/kvstore"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/rusticinstaller"
	"github.com/garethgeorge/backrest/webui"
	"github.com/mattn/go-colorable"
	atomicfile "github.com/natefinch/atomic"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"gopkg.in/natefinch/lumberjack.v2"
)

var installDepsOnly = flag.Bool("install-deps-only", false, "install dependencies and exit")
var printVersion = flag.Bool("version", false, "print version and exit")
var validateConfig = flag.Bool("validate-config", false, "validate config (or --external-config) offline and exit")

var (
	version = "unknown"
	commit  = "unknown"
)

// onOpLogReady, when set, is invoked with the OpLog once it is constructed.
// The tray build (-tags tray) uses it to drive a status-reflecting menu bar
// icon. It stays nil in non-tray builds, so this adds no behavior there.
var onOpLogReady func(*oplog.OpLog)

func runApp(parentCtx context.Context) error {
	flag.Parse()
	if *printVersion {
		fmt.Printf("backrest version: %s, commit: %s\n", version, commit)
		os.Exit(0)
	}
	if *validateConfig {
		if err := validateConfigOffline(); err != nil {
			fmt.Fprintf(os.Stderr, "config validation failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("config is valid")
		os.Exit(0)
	}
	installLoggers(version, commit)

	// Install dependencies if requested
	resticPath, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		zap.L().Fatal("error finding or installing restic", zap.Error(err))
	}
	var rusticPath string
	if env.EnableRustic() {
		rusticPath, err = rusticinstaller.FindOrInstallRusticBinary()
		if err != nil {
			zap.L().Fatal("error finding or installing rustic", zap.Error(err))
		}
		zap.L().Info("rustic engine enabled", zap.String("rustic_path", rusticPath))
	}
	if *installDepsOnly {
		zap.L().Info("dependencies installed, exiting")
		return nil
	}

	// Setup context and signal handling
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()
	go onterm(os.Interrupt, cancel)
	go onterm(os.Interrupt, newForceKillHandler())

	// Create dependency components
	configMgr, err := newAppConfigManager()
	if err != nil {
		zap.L().Fatal("error initializing config", zap.Error(err))
	}
	if _, err := configMgr.Get(); err != nil {
		zap.L().Fatal("error loading config", zap.Error(err))
	}
	if configMgr.IsReadOnly() {
		zap.L().Info("external config mode active (API/UI config mutations disabled)",
			zap.String("external_config", env.ExternalConfigPath()))
	}
	if _, ok := configMgr.Store.(config.ReloadableStore); ok {
		go onReloadSignal(ctx, func() {
			zap.L().Info("received reload signal, reloading config")
			if _, err := configMgr.Reload(); err != nil {
				zap.L().Error("failed to reload external config, keeping previous config active", zap.Error(err))
				return
			}
			zap.L().Info("external config reloaded successfully")
		})
	}

	opLog, opLogStore, err := newOpLog()
	if err != nil {
		zap.L().Fatal("error creating oplog", zap.Error(err))
	}
	defer opLogStore.Close()

	// onOpLogReady lets the system tray (when built with -tags tray) observe
	// operation status in-process to reflect backup state in its icon. It is
	// nil in non-tray builds.
	if onOpLogReady != nil {
		onOpLogReady(opLog)
	}

	logStore, unsubscribeLogStore, err := newLogStore(opLog)
	if err != nil {
		zap.L().Fatal("error creating log store", zap.Error(err))
	}
	defer func() {
		if err := logStore.Close(); err != nil {
			zap.L().Warn("error closing log store", zap.Error(err))
		}
	}()
	defer unsubscribeLogStore()

	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{
		BinPath:      resticPath,
		VersionProbe: resticinstaller.GetResticVersion,
	})
	if rusticPath != "" {
		engines.Register(repo.EngineRustic, repo.EngineConfig{
			BinPath:      rusticPath,
			VersionProbe: rusticinstaller.GetRusticVersion,
		})
	}
	dockerClient := docker.NewClientFromEnv()
	dockerMgr := docker.NewManager(dockerClient, configMgr)
	hookRegistry := types.DefaultRegistry().Clone()
	types.RegisterStateful(hookRegistry, types.NewDockerLifecycleHandler(dockerClient))

	orch, err := orchestrator.NewOrchestratorWithEngines(
		engines,
		configMgr,
		opLog,
		logStore,
		orchestrator.WithBackupPathResolver(dockerMgr),
		orchestrator.WithHookRegistry(hookRegistry),
	)
	if err != nil {
		zap.L().Fatal("error creating orchestrator", zap.Error(err))
	}

	kvdbPath := filepath.Join(env.DataDir(), "kvdb.sqlite")
	sharedKvdb, err := kvstore.NewSqliteDbForKvStore(kvdbPath)
	if err != nil {
		zap.L().Fatal("error creating general kvstore database pool", zap.Error(err))
	}
	defer sharedKvdb.Close()

	peerStateManager, err := syncapi.NewSqlitePeerStateManager(sharedKvdb)
	if err != nil {
		zap.L().Fatal("error creating peer state manager", zap.Error(err))
	}
	kvstore.ChmodSqliteFiles(kvdbPath)
	syncMgr := syncapi.NewSyncManager(configMgr, opLog, orch, peerStateManager)
	authenticator := newAuthenticator(configMgr)

	// Start background services
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		orch.Run(ctx)
	}()
	go func() {
		defer wg.Done()
		syncMgr.RunSync(ctx)
	}()
	go func() {
		defer wg.Done()
		dockerMgr.Run(ctx)
	}()

	// Setup and start HTTP server
	server := newServer(ctx, serverDeps{
		configMgr:        configMgr,
		peerStateManager: peerStateManager,
		orch:             orch,
		opLog:            opLog,
		logStore:         logStore,
		syncMgr:          syncMgr,
		authenticator:    authenticator,
		dockerProvider:   dockerMgr,
	})
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			zap.L().Warn("HTTP server graceful shutdown failed, forcing close", zap.Error(err))
			_ = server.Close()
		}
	}()

	zap.L().Info("starting web server", zap.String("addr", server.Addr))
	if err = server.ListenAndServe(); errors.Is(err, http.ErrServerClosed) {
		err = nil
	} else if err != nil {
		zap.L().Error("error starting server", zap.Error(err))
	}
	cancel()
	<-shutdownDone
	zap.L().Info("HTTP gateway shutdown")

	wg.Wait()
	return err
}

func createConfigStore() config.ConfigStore {
	var store config.ConfigStore = &config.JsonFileStore{Path: env.ConfigFilePath()}
	if extPath := env.ExternalConfigPath(); extPath != "" {
		store = config.NewExternalConfigStore(store, extPath)
	}
	return store
}

func newAppConfigManager() (*config.ConfigManager, error) {
	configMgr := &config.ConfigManager{
		Store: createConfigStore(),
	}
	if _, err := configMgr.Get(); err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return configMgr, nil
}

func validateConfigOffline() error {
	if extPath := env.ExternalConfigPath(); extPath != "" {
		ext, err := config.LoadExternalConfig(extPath)
		if err != nil {
			return err
		}
		if _, err := config.ReconcileExternalConfig(nil, ext); err != nil {
			return err
		}
		return nil
	}

	cfgPath := env.ConfigFilePath()
	cfg, err := (&config.JsonFileStore{Path: cfgPath}).Get()
	if err != nil {
		if errors.Is(err, config.ErrConfigNotFound) {
			return fmt.Errorf("config file not found at %q", cfgPath)
		}
		return err
	}
	if cfg.GetExternalConfigState() != nil {
		return config.ErrExternalConfigRequired
	}
	if _, err := config.PopulateRequiredFields(cfg); err != nil {
		return fmt.Errorf("populate required fields: %w", err)
	}
	if cfg.Version < migrations.CurrentVersion {
		if err := migrations.ApplyMigrations(cfg); err != nil {
			return fmt.Errorf("apply migrations: %w", err)
		}
		if _, err := config.PopulateRequiredFields(cfg); err != nil {
			return fmt.Errorf("populate required fields after migration: %w", err)
		}
	}
	return config.ValidateConfig(cfg)
}

func newOpLog() (*oplog.OpLog, *sqlitestore.SqliteStore, error) {
	oplogFile := filepath.Join(env.DataDir(), "oplog.sqlite")
	opLog, opstore, err := openOpLog(oplogFile, oplog.ApplyMigrations)
	if errors.Is(err, sqlitestore.ErrLocked) {
		zap.L().Fatal("oplog is locked by another instance of backrest", zap.String("data_dir", env.DataDir()))
	}
	return opLog, opstore, err
}

func openOpLog(oplogFile string, applyMigrations func(*oplog.OpLog) error) (*oplog.OpLog, *sqlitestore.SqliteStore, error) {
	opstore, err := sqlitestore.OpenSqliteStoreWithMigration(oplogFile, func(store *sqlitestore.SqliteStore) error {
		log, err := oplog.NewOpLog(store)
		if err != nil {
			return fmt.Errorf("create oplog: %w", err)
		}
		if applyMigrations != nil {
			if err := applyMigrations(log); err != nil {
				return fmt.Errorf("apply oplog migrations: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	log, err := oplog.NewOpLog(opstore)
	if err != nil {
		_ = opstore.Close()
		return nil, nil, err
	}
	return log, opstore, nil
}

func newLogStore(opLog *oplog.OpLog) (*logstore.LogStore, func(), error) {
	logStore, err := logstore.NewLogStore(filepath.Join(env.DataDir(), "tasklogs"))
	if err != nil {
		return nil, nil, err
	}
	logstore.MigrateTarLogsInDir(logStore, filepath.Join(env.DataDir(), "rotatinglogs"))

	sub := opLog.Subscribe()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ev := range sub.Events() {
			if ev.Event != oplog.OPERATION_DELETED {
				continue
			}
			for _, op := range ev.Ops {
				if err := logStore.DeleteWithParent(op.Id); err != nil {
					zap.L().Warn("error deleting logs for operation", zap.Int64("op_id", op.Id), zap.Error(err))
				}
			}
		}
	}()

	unsubscribe := func() {
		opLog.Unsubscribe(sub)
		wg.Wait()
	}

	return logStore, unsubscribe, nil
}

func newAuthenticator(configMgr *config.ConfigManager) *auth.Authenticator {
	secretFile := filepath.Join(env.DataDir(), "jwt-secret")
	data, err := loadOrCreateJWTSecret(secretFile)
	if err != nil {
		zap.L().Fatal("error initializing auth secret", zap.Error(err))
	}
	return auth.NewAuthenticator(data, configMgr)
}

func loadOrCreateJWTSecret(secretFile string) ([]byte, error) {
	data, err := os.ReadFile(secretFile)
	if err == nil {
		if len(data) < 32 {
			return nil, fmt.Errorf("auth secret %q is too short (%d bytes, minimum 32)", secretFile, len(data))
		}
		zap.L().Debug("loading auth secret from file")
		return data, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read auth secret %q: %w", secretFile, err)
	}
	zap.L().Info("generating new auth secret")
	secret := make([]byte, 64)
	rand.Read(secret) // never returns an error in Go 1.24+
	if err := os.MkdirAll(filepath.Dir(secretFile), 0700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if err := atomicfile.WriteFile(secretFile, bytes.NewReader(secret)); err != nil {
		return nil, fmt.Errorf("write auth secret: %w", err)
	}
	if err := os.Chmod(secretFile, 0600); err != nil {
		return nil, fmt.Errorf("chmod auth secret: %w", err)
	}
	return secret, nil
}

type serverDeps struct {
	configMgr        *config.ConfigManager
	peerStateManager syncapi.PeerStateManager
	orch             *orchestrator.Orchestrator
	opLog            *oplog.OpLog
	logStore         *logstore.LogStore
	syncMgr          *syncapi.SyncManager
	authenticator    *auth.Authenticator
	dockerProvider   api.DockerProvider
}

func newServer(ctx context.Context, d serverDeps) *http.Server {
	var handler http.Handler = newRootMux(d)
	if version == "unknown" { // dev build, enable CORS for local development
		handler = newCorsMiddleware(handler)
	}

	return &http.Server{
		Addr:              env.BindAddress(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler: h2c.NewHandler(handler, &http2.Server{
			// Ping HTTP/2 peers that have been silent for a while and drop the
			// connection if they do not answer. Without this, a multihost sync
			// client that vanishes without closing its connection (sleep, power
			// loss, network drop) stays "connected" until TCP gives up, which
			// takes many minutes. The sync client sets the same timeout.
			ReadIdleTimeout: 60 * time.Second,
		}),
	}
}

func newRootMux(d serverDeps) *http.ServeMux {
	// Authenticated routes
	authedMux := http.NewServeMux()
	authedMux.Handle(v1connect.NewBackrestHandler(
		api.NewBackrestHandler(d.configMgr, d.peerStateManager, d.orch, d.opLog, d.logStore, api.WithDockerProvider(d.dockerProvider)),
	))
	authedMux.Handle(v1connect.NewBackrestUIHandler(
		api.NewBackrestUIHandler(d.configMgr, d.orch, d.opLog, d.dockerProvider),
	))
	authedMux.Handle(v1syncconnect.NewBackrestSyncStateServiceHandler(
		syncapi.NewBackrestSyncStateHandler(d.syncMgr),
	))
	metric.GetRegistry().SetBuildInfo(version, commit)
	authedMux.Handle("/metrics", metric.GetRegistry().Handler())
	authPath, authHandler := v1connect.NewAuthenticationHandler(api.NewAuthenticationHandler(d.authenticator))
	authedMux.Handle(authPath, authHandler)

	// Unauthenticated routes
	unauthedMux := http.NewServeMux()
	unauthedMux.Handle(v1connect.AuthenticationLoginProcedure, authHandler)
	unauthedMux.Handle(v1syncconnect.NewBackrestSyncServiceHandler(
		syncapi.NewBackrestSyncHandler(d.syncMgr),
	))
	unauthedMux.HandleFunc("/healthz", health.LivenessHandler)
	unauthedMux.HandleFunc("/readyz", health.ReadyHandler(d.opLog))
	unauthedMux.Handle("/download/", http.StripPrefix("/download", api.NewDownloadHandler(d.opLog, d.orch)))

	// Root mux to dispatch to authenticated or unauthenticated handlers
	rootMux := http.NewServeMux()

	// Create a fall through handler which tries the muxes in order to find one to handle the route.
	rootMux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check if unauthedMux has a handler for this path
		handler, pattern := unauthedMux.Handler(r)
		if pattern != "" {
			handler.ServeHTTP(w, r)
			return
		}

		// Check if the mux can provide a handler for the authenticated routes
		handler, pattern = authedMux.Handler(r)
		if pattern != "" {
			auth.RequireAuthentication(handler, d.authenticator).ServeHTTP(w, r)
			return
		}

		// Fall back to web UI handler.
		webui.Handler().ServeHTTP(w, r)
	}))

	return rootMux
}

func newCorsMiddleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Connect-Protocol-Version, Connect-Timeout-Ms, Authorization, Accept-Encoding")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func onterm(s os.Signal, callback func()) {
	sigchan := make(chan os.Signal, 1)
	signal.Notify(sigchan, s, syscall.SIGTERM)
	for {
		<-sigchan
		callback()
	}
}

func newForceKillHandler() func() {
	var times atomic.Int32
	return func() {
		if times.Load() > 0 {
			buf := make([]byte, 1<<16)
			runtime.Stack(buf, true)
			os.Stderr.Write(buf)
			zap.L().Fatal("dumped all running coroutine stack traces, forcing termination")
		}
		times.Add(1)
		zap.L().Warn("attempting graceful shutdown, to force termination press Ctrl+C again")
	}
}

func installLoggers(version, commit string) {
	// Pretty logging for console
	c := zap.NewDevelopmentEncoderConfig()
	c.EncodeLevel = zapcore.CapitalColorLevelEncoder
	c.EncodeTime = zapcore.ISO8601TimeEncoder

	logLevel := zapcore.InfoLevel
	if version == "unknown" { // dev build
		logLevel = zapcore.DebugLevel
	}
	pretty := zapcore.NewCore(
		zapcore.NewConsoleEncoder(c),
		zapcore.AddSync(colorable.NewColorableStdout()),
		logLevel,
	)

	// JSON logging to log directory
	logsDir := env.LogsPath()
	if err := os.MkdirAll(logsDir, 0700); err != nil {
		zap.ReplaceGlobals(zap.New(pretty))
		zap.L().Error("error creating logs directory, will only log to console for now", zap.String("path", logsDir), zap.Error(err))
		return
	}

	writer := &lumberjack.Logger{
		Filename:   filepath.Join(logsDir, "backrest.log"),
		MaxSize:    5, // megabytes
		MaxBackups: 3,
		MaxAge:     14,
		Compress:   true,
	}

	ugly := zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.AddSync(writer),
		zapcore.DebugLevel,
	)

	zap.ReplaceGlobals(zap.New(zapcore.NewTee(pretty, ugly)))
	zap.L().Info("backrest starting", zap.String("version", version), zap.String("commit", commit), zap.String("log_dir", logsDir))
}
