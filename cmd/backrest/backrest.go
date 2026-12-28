package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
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
	"github.com/garethgeorge/backrest/internal/secret"
	"github.com/garethgeorge/backrest/internal/security"
	"github.com/garethgeorge/backrest/webui"
	"github.com/mattn/go-colorable"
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

func runApp() {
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
		return
	}

	// Build and activate security policy before loading config (protects ${file:...} secret expansion)
	internalDirs := []string{
		env.DataDir(),
		filepath.Dir(env.ConfigFilePath()),
		env.SSHDir(),
	}
	if cacheDir := os.Getenv("XDG_CACHE_HOME"); cacheDir != "" {
		internalDirs = append(internalDirs, cacheDir)
	}
	sandboxBinPath, _ := os.Executable()
	secPolicy, err := security.NewPolicy(security.Config{
		Profile:            env.SecurityProfile(),
		Allow:              env.SecurityAllow(),
		Deny:               env.SecurityDeny(),
		AllowedPaths:       env.AllowedPaths(),
		WritablePaths:      env.WritablePaths(),
		DeniedPaths:        env.DeniedPaths(),
		SecretDirs:         env.SecretDirs(),
		InternalDirs:       internalDirs,
		ExternalConfigMode: env.ExternalConfigPath() != "",
		SandboxBinPath:     sandboxBinPath,
	})
	if err != nil {
		zap.L().Fatal("invalid security configuration", zap.Error(err))
	}
	secret.SetFilePathValidator(secPolicy.CheckSecretFilePath)
	zap.L().Info("security policy active",
		zap.String("profile", string(secPolicy.Profile())),
		zap.Bool("seccomp_nofork_active", secPolicy.SeccompActive()),
		zap.Bool("landlock_active", secPolicy.LandlockActive()),
		zap.Int("landlock_abi", security.LandlockABIVersion()),
		zap.Strings("allowed_capabilities", secPolicy.AllowedCapabilities()),
		zap.Strings("allowed_paths", secPolicy.AllowedPaths()),
		zap.Strings("writable_paths", secPolicy.WritablePaths()),
		zap.Strings("denied_paths", secPolicy.DeniedPaths()),
	)

	// Setup context and signal handling
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go onterm(os.Interrupt, cancel)
	go onterm(os.Interrupt, newForceKillHandler())

	// Create dependency components
	configMgr, err := newAppConfigManagerWithSecurity(secPolicy)
	if err != nil {
		zap.L().Fatal("error initializing config", zap.Error(err))
	}
	cfg, err := configMgr.Get()
	if err != nil {
		zap.L().Fatal("error loading config", zap.Error(err))
	}
	maybeHintHardenedProfile(cfg, internalDirs)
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

	opLog, opLogStore, err := newOpLog(cfg)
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
	defer unsubscribeLogStore()
	defer func() {
		if err := logStore.Close(); err != nil {
			zap.L().Warn("error closing log store", zap.Error(err))
		}
	}()

	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{
		BinPath:      resticPath,
		VersionProbe: resticinstaller.GetResticVersion,
	}).WithSecurityPolicy(secPolicy)
	if rusticPath != "" {
		engines.Register(repo.EngineRustic, repo.EngineConfig{
			BinPath:      rusticPath,
			VersionProbe: rusticinstaller.GetRusticVersion,
		})
	}
	dockerClient := docker.NewClientFromEnv()
	dockerMgr := docker.NewManager(dockerClient, configMgr)
	hookRegistry := types.DefaultRegistry().Clone()
	hookRegistry.RegisterHandler(types.NewDockerHandler(dockerClient))
	types.ApplySecurityPolicy(hookRegistry, secPolicy)

	orchOpts := []orchestrator.Option{
		orchestrator.WithHookRegistry(hookRegistry),
		orchestrator.WithSecurityPolicy(secPolicy),
	}
	var dockerProvider api.DockerProvider
	if secPolicy.Allows(security.CapDockerRead) {
		orchOpts = append(orchOpts, orchestrator.WithBackupPathResolver(dockerMgr))
		dockerProvider = dockerMgr
	}
	orch, err := orchestrator.NewOrchestratorWithEngines(
		engines,
		configMgr,
		opLog,
		logStore,
		orchOpts...,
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
	syncMgr := syncapi.NewSyncManager(configMgr, opLog, orch, peerStateManager)
	authenticator := newAuthenticator(configMgr)

	// Start background services
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		orch.Run(ctx)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		syncMgr.RunSync(ctx)
	}()
	if secPolicy.Allows(security.CapDockerRead) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dockerMgr.Run(ctx)
		}()
	}

	// Setup and start HTTP server
	server := newServer(configMgr, peerStateManager, orch, opLog, logStore, syncMgr, authenticator, dockerProvider, secPolicy)
	go func() {
		<-ctx.Done()
		server.Shutdown(context.Background())
	}()

	zap.L().Info("starting web server", zap.String("addr", server.Addr))
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		zap.L().Error("error starting server", zap.Error(err))
	}
	zap.L().Info("HTTP gateway shutdown")

	wg.Wait()
}

func createConfigStore() config.ConfigStore {
	var store config.ConfigStore = &config.JsonFileStore{Path: env.ConfigFilePath()}
	if extPath := env.ExternalConfigPath(); extPath != "" {
		store = config.NewExternalConfigStore(store, extPath)
	}
	return store
}

func newAppConfigManager() (*config.ConfigManager, error) {
	return newAppConfigManagerWithSecurity(nil)
}

func newAppConfigManagerWithSecurity(secPolicy *security.Policy) (*config.ConfigManager, error) {
	configMgr := &config.ConfigManager{
		Store: config.NewSecurityPolicyStore(createConfigStore(), secPolicy),
	}
	if _, err := configMgr.Get(); err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return configMgr, nil
}

func maybeHintHardenedProfile(cfg *v1.Config, internalDirs []string) bool {
	if env.SecurityProfile() != "" || len(env.SecurityAllow()) > 0 || len(env.SecurityDeny()) > 0 || cfg.GetInstance() == "" {
		return false
	}
	candidate, err := security.NewPolicy(security.Config{
		Profile:            string(security.ProfileHardened),
		AllowedPaths:       env.AllowedPaths(),
		WritablePaths:      env.WritablePaths(),
		DeniedPaths:        env.DeniedPaths(),
		SecretDirs:         env.SecretDirs(),
		InternalDirs:       internalDirs,
		ExternalConfigMode: env.ExternalConfigPath() != "",
	})
	if err != nil {
		return false
	}
	ok, _ := security.CheckHardenedCompatibility(cfg, candidate)
	if ok {
		zap.L().Info("configuration appears compatible with the hardened security profile; consider enabling --security-profile=hardened or BACKREST_SECURITY_PROFILE=hardened")
	}
	return ok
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

func newOpLog(cfg *v1.Config) (*oplog.OpLog, *sqlitestore.SqliteStore, error) {
	oplogFile := filepath.Join(env.DataDir(), "oplog.sqlite")
	opLog, opstore, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if errors.Is(err, sqlitestore.ErrLocked) {
		zap.L().Fatal("oplog is locked by another instance of backrest", zap.String("data_dir", env.DataDir()))
	}
	return opLog, opstore, err
}

func openOpLog(oplogFile string, cfg *v1.Config, applyMigrations func(*oplog.OpLog) error) (*oplog.OpLog, *sqlitestore.SqliteStore, error) {
	opstore, err := sqlitestore.OpenSqliteStoreWithMigration(oplogFile, func(store *sqlitestore.SqliteStore) error {
		if err := migratePopulateGuids(store, cfg); err != nil {
			return fmt.Errorf("populate repo GUIDs: %w", err)
		}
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

	deleteLogsForOp := func(ops []*v1.Operation, event oplog.OperationEvent) {
		if event != oplog.OPERATION_DELETED {
			return
		}
		for _, op := range ops {
			if err := logStore.DeleteWithParent(op.Id); err != nil {
				zap.L().Warn("error deleting logs for operation", zap.Int64("op_id", op.Id), zap.Error(err))
			}
		}
	}
	opLog.Subscribe(oplog.Query{}, &deleteLogsForOp)

	unsubscribe := func() {
		opLog.Unsubscribe(&deleteLogsForOp)
	}

	return logStore, unsubscribe, nil
}

func newAuthenticator(configMgr *config.ConfigManager) *auth.Authenticator {
	secretFile := filepath.Join(env.DataDir(), "jwt-secret")
	data, err := os.ReadFile(secretFile)
	if err != nil {
		zap.L().Info("generating new auth secret")
		secret := make([]byte, 64)
		if n, err := rand.Read(secret); err != nil || n != 64 {
			zap.L().Fatal("error generating secret", zap.Error(err))
		}
		if err := os.MkdirAll(env.DataDir(), 0700); err != nil {
			zap.L().Fatal("error creating data directory", zap.Error(err))
		}
		if err := os.WriteFile(secretFile, secret, 0600); err != nil {
			zap.L().Fatal("error writing secret to file", zap.Error(err))
		}
		data = secret
	} else {
		zap.L().Debug("loading auth secret from file")
	}
	return auth.NewAuthenticator(data, configMgr)
}

func newServer(
	configMgr *config.ConfigManager,
	peerStateManager syncapi.PeerStateManager,
	orch *orchestrator.Orchestrator,
	opLog *oplog.OpLog,
	logStore *logstore.LogStore,
	syncMgr *syncapi.SyncManager,
	authenticator *auth.Authenticator,
	dockerProvider api.DockerProvider,
	secPolicy *security.Policy,
) *http.Server {
	// API Handlers
	apiBackrestHandler := api.NewBackrestHandler(
		configMgr,
		peerStateManager,
		orch,
		opLog,
		logStore,
		api.WithDockerProvider(dockerProvider),
		api.WithSecurityPolicy(secPolicy),
	)
	apiAuthenticationHandler := api.NewAuthenticationHandler(authenticator)
	syncHandler := syncapi.NewBackrestSyncHandler(syncMgr)
	syncStateHandler := syncapi.NewBackrestSyncStateHandler(syncMgr)
	downloadHandler := api.NewDownloadHandler(opLog, orch)

	// Routing
	readyHandler := health.ReadyHandler(opLog)
	rootMux := newRootMux(apiBackrestHandler, apiAuthenticationHandler, syncHandler, syncStateHandler, downloadHandler, authenticator, readyHandler)

	var handler http.Handler = rootMux
	if version == "unknown" { // dev build, enable CORS for local development
		handler = newCorsMiddleware(rootMux)
	}

	return &http.Server{
		Addr: env.BindAddress(),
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

func newRootMux(
	apiBackrestHandler v1connect.BackrestHandler,
	apiAuthenticationHandler v1connect.AuthenticationHandler,
	syncHandler v1syncconnect.BackrestSyncServiceHandler,
	syncStateHandler v1syncconnect.BackrestSyncStateServiceHandler,
	downloadHandler http.Handler,
	authenticator *auth.Authenticator,
	readyHandler http.HandlerFunc,
) *http.ServeMux {
	// Authenticated routes
	authedMux := http.NewServeMux()
	backrestPath, backrestHandler := v1connect.NewBackrestHandler(apiBackrestHandler)
	authedMux.Handle(backrestPath, backrestHandler)
	syncStatePath, syncStateHandlerUnauthed := v1syncconnect.NewBackrestSyncStateServiceHandler(syncStateHandler)
	authedMux.Handle(syncStatePath, syncStateHandlerUnauthed)
	metric.GetRegistry().SetBuildInfo(version, commit)
	authedMux.Handle("/metrics", metric.GetRegistry().Handler())

	// Unauthenticated routes
	unauthedMux := http.NewServeMux()
	authPath, authHandler := v1connect.NewAuthenticationHandler(apiAuthenticationHandler)
	unauthedMux.Handle(authPath, authHandler)
	syncPath, syncHandlerUnauthed := v1syncconnect.NewBackrestSyncServiceHandler(syncHandler)
	unauthedMux.Handle(syncPath, syncHandlerUnauthed)
	unauthedMux.HandleFunc("/healthz", health.LivenessHandler)
	unauthedMux.HandleFunc("/readyz", readyHandler)
	unauthedMux.Handle("/download/", http.StripPrefix("/download", downloadHandler))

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
			auth.RequireAuthentication(handler, authenticator).ServeHTTP(w, r)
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
	if err := os.MkdirAll(logsDir, 0755); err != nil {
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

func migratePopulateGuids(logstore oplog.OpStore, cfg *v1.Config) error {
	repoToGUID := make(map[string]string)
	if cfg != nil {
		for _, repo := range cfg.Repos {
			if repo.Guid != "" {
				repoToGUID[repo.Id] = repo.Guid
			}
		}
	}
	getGuid := func(id string) string {
		if guid, ok := repoToGUID[id]; ok {
			return guid
		}
		h := sha256.New()
		h.Write([]byte(id))
		newGuid := hex.EncodeToString(h.Sum(nil))
		repoToGUID[id] = newGuid
		return newGuid
	}

	migratedOpCount := 0
	inscopeOperations := 0
	if err := logstore.Transform(oplog.Query{}.SetRepoGUID(""), func(op *v1.Operation) (*v1.Operation, error) {
		inscopeOperations++
		if op.RepoGuid != "" {
			return nil, nil
		}
		op.RepoGuid = getGuid(op.RepoId)
		migratedOpCount++
		return op, nil
	}); err != nil {
		return fmt.Errorf("error populating repo GUIDs for existing operations: %w", err)
	} else if migratedOpCount > 0 {
		zap.L().Info("populated repo GUIDs for existing operations", zap.Int("count", migratedOpCount))
	}
	return nil
}
