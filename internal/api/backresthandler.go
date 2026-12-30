package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1/v1connect"
	"github.com/garethgeorge/backrest/internal/api/sftputil"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/api/syncapi/permissions"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/eventemitter"
	hooktypes "github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	orchestratorlogging "github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/rusticinstaller"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// DockerProvider serves Docker container discovery snapshots to the API layer.
type DockerProvider interface {
	ListContainers(ctx context.Context, forceRefresh bool) *v1.ListDockerContainersResponse
}

// DockerChangeNotifier is optionally implemented by a DockerProvider to emit container cache changes.
type DockerChangeNotifier interface {
	OnContainersChanged() *eventemitter.EventEmitter[struct{}]
}

type BackrestHandler struct {
	v1connect.UnimplementedBackrestHandler
	config           config.ConfigStore
	orchestrator     *orchestrator.Orchestrator
	oplog            *oplog.OpLog
	logStore         *logstore.LogStore
	peerStateManager syncapi.PeerStateManager
	dockerProvider   DockerProvider
}

var _ v1connect.BackrestHandler = &BackrestHandler{}

// HandlerOption configures optional dependencies on a BackrestHandler.
type HandlerOption func(*BackrestHandler)

// WithDockerProvider attaches a DockerProvider used by GetStateEvents.
func WithDockerProvider(p DockerProvider) HandlerOption {
	return func(s *BackrestHandler) {
		s.dockerProvider = p
	}
}

func NewBackrestHandler(config config.ConfigStore, peerStateManager syncapi.PeerStateManager, orchestrator *orchestrator.Orchestrator, oplog *oplog.OpLog, logStore *logstore.LogStore, opts ...HandlerOption) *BackrestHandler {
	s := &BackrestHandler{
		config:           config,
		orchestrator:     orchestrator,
		oplog:            oplog,
		logStore:         logStore,
		peerStateManager: peerStateManager,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	return s
}

func mapConfigError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, config.ErrConfigReadOnly) {
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	if errors.Is(err, config.ErrConfigValidation) {
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
	return err
}

// GetConfig implements GET /v1/config
func (s *BackrestHandler) GetConfig(ctx context.Context, req *connect.Request[emptypb.Empty]) (*connect.Response[v1.Config], error) {
	c, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	return connect.NewResponse(config.SanitizeForNetwork(c)), nil
}

// SetConfig implements POST /v1/config
func (s *BackrestHandler) SetConfig(ctx context.Context, req *connect.Request[v1.Config]) (*connect.Response[v1.Config], error) {
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		if cfg.Modno != req.Msg.Modno {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("config modno mismatch, reload and try again"))
		}
		rehydrated, err := config.RehydrateNetworkSanitizedConfig(req.Msg, cfg)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("rehydrate secrets: %w", err))
		}
		rehydrated.Modno++
		return rehydrated, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to update config: %w", mapConfigError(err))
	}

	if s.orchestrator != nil {
		if err := s.orchestrator.RefreshConfig(); err != nil {
			zap.S().Errorf("orchestrator failed to apply config after SetConfig: %v", err)
		}
	}

	newConfig, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get newly set config: %w", err)
	}
	return connect.NewResponse(config.SanitizeForNetwork(newConfig)), nil
}

// prepareCandidateConfigWithRepo unseals secrets in r against baseCfg and
// upserts r into a clone of baseCfg, returning the cloned config and any
// previously-existing repo with the same ID.
func (s *BackrestHandler) prepareCandidateConfigWithRepo(baseCfg *v1.Config, r *v1.Repo) (cfg *v1.Config, oldRepo *v1.Repo, err error) {
	if err := config.UnsealMessage(r, baseCfg); err != nil {
		return nil, nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unseal repo secrets: %w", err))
	}
	cfg = proto.Clone(baseCfg).(*v1.Config)
	if idx := slices.IndexFunc(cfg.Repos, func(x *v1.Repo) bool { return x.Id == r.Id }); idx != -1 {
		oldRepo = cfg.Repos[idx]
		cfg.Repos[idx] = r
	} else {
		cfg.Repos = append(cfg.Repos, r)
	}
	return cfg, oldRepo, nil
}

func resolveEngineBin(engine repo.Engine) (string, error) {
	if engine == repo.EngineRustic {
		if !env.EnableRustic() {
			return "", connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%w: rustic engine is not enabled on this server (start backrest with --enable-rustic or BACKREST_ENABLE_RUSTIC=true)", repo.ErrEngineNotAvailable))
		}
		bin, err := rusticinstaller.FindOrInstallRusticBinary()
		if err != nil {
			return "", fmt.Errorf("failed to find or install rustic binary: %w", err)
		}
		return bin, nil
	}
	bin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		return "", fmt.Errorf("failed to find or install restic binary: %w", err)
	}
	return bin, nil
}

// checkEngineAvailable verifies the backup engine requested by r is enabled and
// available on this server without expanding secrets or instantiating a client.
func (s *BackrestHandler) checkEngineAvailable(r *v1.Repo) error {
	engine := repo.EngineFromProto(r)
	if s.orchestrator != nil {
		for _, e := range s.orchestrator.Capabilities().GetEngines() {
			if e.GetEngine() == engine.ToProto() && e.GetAvailable() {
				return nil
			}
		}
		if engine == repo.EngineRustic {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%w: repo %q uses rustic engine, which is not enabled on this server (start backrest with --enable-rustic or BACKREST_ENABLE_RUSTIC=true)", repo.ErrEngineNotAvailable, r.GetId()))
		}
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%w: repo %q uses engine %q, which is not available on this server", repo.ErrEngineNotAvailable, r.GetId(), engine))
	}
	_, err := resolveEngineBin(engine)
	return err
}

func (s *BackrestHandler) newRepoOrchestrator(cfg *v1.Config, r *v1.Repo) (*repo.RepoOrchestrator, error) {
	if s.orchestrator != nil {
		orch, err := s.orchestrator.NewRepoOrchestrator(cfg, r)
		if err != nil {
			if errors.Is(err, repo.ErrEngineNotAvailable) {
				return nil, connect.NewError(connect.CodeFailedPrecondition, err)
			}
			return nil, fmt.Errorf("failed to configure repo: %w", err)
		}
		return orch, nil
	}
	engine := repo.EngineFromProto(r)
	bin, err := resolveEngineBin(engine)
	if err != nil {
		return nil, err
	}
	orch, err := repo.NewRepoOrchestratorWithEngine(cfg, r, engine, bin)
	if err != nil {
		return nil, fmt.Errorf("failed to configure repo: %w", err)
	}
	return orch, nil
}

// cloneConfigWithRepo fetches the current config and upserts r into a clone of it,
// then locates the engine binary and builds a RepoOrchestrator for r against the cloned config.
// oldRepo is the previously-existing repo with the same ID, or nil if r is new.
func (s *BackrestHandler) cloneConfigWithRepo(r *v1.Repo) (cfg *v1.Config, oldRepo *v1.Repo, orch *repo.RepoOrchestrator, err error) {
	baseCfg, err := s.config.Get()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to get config: %w", err)
	}
	cfg, oldRepo, err = s.prepareCandidateConfigWithRepo(baseCfg, r)
	if err != nil {
		return nil, nil, nil, err
	}
	orch, err = s.newRepoOrchestrator(cfg, r)
	if err != nil {
		return nil, nil, nil, err
	}
	return cfg, oldRepo, orch, nil
}

func (s *BackrestHandler) CheckRepoExists(ctx context.Context, req *connect.Request[v1.CheckRepoExistsRequest]) (*connect.Response[v1.CheckRepoExistsResponse], error) {
	if req.Msg.GetRepo() == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("repo is required"))
	}
	repoCfg := proto.Clone(req.Msg.GetRepo()).(*v1.Repo)
	if repoCfg.Guid == "" && !repoCfg.AutoInitialize {
		repoCfg.Guid = cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	}

	c, oldRepo, r, err := s.cloneConfigWithRepo(repoCfg)
	if err != nil {
		return nil, err
	}

	if err := config.ValidateConfig(c); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("validation error: %w", err))
	}

	if err := repo.ValidateRepoPassword(repoCfg); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("validation error: %w", err))
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if err := r.Exists(ctx); err != nil {
		resp, err := classifyCheckRepoExistsError(ctx, r, repoCfg.Id, err)
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(resp), nil
	}
	if oldRepo != nil && oldRepo.Uri != repoCfg.Uri && oldRepo.Guid != "" && !config.IsLegacyPlaceholderGUID(oldRepo) {
		if guid, err := r.RepoGUID(); err == nil {
			if err := validateRepoGUIDOnURIChange(oldRepo, repoCfg.Uri, guid); err != nil {
				return connect.NewResponse(&v1.CheckRepoExistsResponse{
					Exists: true,
					Error:  err.Error(),
				}), nil
			}
		}
	}
	return connect.NewResponse(&v1.CheckRepoExistsResponse{Exists: true}), nil
}

// hostKeyVerificationMarkers are substrings (matched case-insensitively) that
// OpenSSH emits to stderr when it refuses to connect because the server's host
// key is unknown or does not match the pinned known_hosts entry. restic's sftp
// backend forwards ssh's stderr into the error it returns.
var hostKeyVerificationMarkers = []string{
	"host key verification failed",
	"remote host identification has changed",
}

func classifyCheckRepoExistsError(ctx context.Context, r *repo.RepoOrchestrator, repoID string, err error) (*v1.CheckRepoExistsResponse, error) {
	zap.S().Debugf("repo %q exists or not: %v", repoID, err)
	if errors.Is(err, restic.ErrRepoNotFound) {
		zap.S().Debugf("repo %q does not exist", repoID)
		return &v1.CheckRepoExistsResponse{Exists: false}, nil
	}
	if r == nil || r.Engine() == repo.EngineRestic {
		// restic's sftp backend shells out to ssh; with an unknown or mismatched
		// host key (and BatchMode=yes) ssh prints a host-key verification failure
		// to stderr, which surfaces inside the wrapped restic error. Report this
		// to the UI so it can offer the host-key trust / Setup SSH Key flow instead
		// of a generic error.
		if isHostKeyVerificationError(err) {
			zap.S().Debugf("repo %q host key untrusted", repoID)
			return &v1.CheckRepoExistsResponse{HostKeyUntrusted: true}, nil
		}
		if r != nil && isSFTPStartupError(err) {
			stderr, probeErr := r.ProbeSFTPStderr(ctx)
			if probeErr != nil {
				if isHostKeyVerificationMessage(stderr) {
					zap.S().Debugf("repo %q host key untrusted (detected via ssh probe)", repoID)
					return &v1.CheckRepoExistsResponse{HostKeyUntrusted: true}, nil
				}
				if trimmed := strings.TrimSpace(stderr); trimmed != "" && !strings.Contains(err.Error(), "subprocess ") {
					err = fmt.Errorf("%w\nssh stderr:\n%s", err, trimmed)
				}
			}
		}
	}
	return nil, err
}

func isHostKeyVerificationMessage(msg string) bool {
	lower := strings.ToLower(msg)
	for _, marker := range hostKeyVerificationMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isHostKeyVerificationError reports whether err (anywhere in its chain of
// wrapped messages) looks like an ssh host-key verification failure.
func isHostKeyVerificationError(err error) bool {
	if err == nil {
		return false
	}
	return isHostKeyVerificationMessage(err.Error())
}

func isSFTPStartupError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unable to start the sftp session")
}

func validateRepoTransition(oldRepo, newRepo *v1.Repo, skipInit bool) error {
	if oldRepo == nil || oldRepo.Guid == "" {
		return nil
	}
	if skipInit {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("cannot skip initialization for already-initialized repo %q", newRepo.Id))
	}
	if repo.EngineFromProto(oldRepo) != repo.EngineFromProto(newRepo) {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("cannot change engine for existing repo %q", newRepo.Id))
	}
	return nil
}

func (s *BackrestHandler) resolveRepoGUID(ctx context.Context, c *v1.Config, oldRepo, newRepo *v1.Repo) (string, error) {
	r, err := s.newRepoOrchestrator(c, newRepo)
	if err != nil {
		return "", err
	}
	if err := repo.ValidateRepoPassword(newRepo); err != nil {
		return "", connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("validation error: %w", err))
	}
	isURIChange := oldRepo != nil && oldRepo.Uri != newRepo.Uri && oldRepo.Guid != ""
	var guid string
	if s.orchestrator != nil {
		guid, err = s.orchestrator.EnsureRepoInitialized(ctx, newRepo, !isURIChange, oldRepo == nil)
	} else if err = r.Exists(ctx); errors.Is(err, restic.ErrRepoNotFound) && !isURIChange {
		err = r.Init(ctx, nil)
	}
	if s.orchestrator == nil && err == nil {
		guid, err = r.RepoGUID()
	}
	if err != nil && isURIChange && errors.Is(err, restic.ErrRepoNotFound) {
		return "", connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("cannot update URI for repo %q: no existing restic repository found at %q (expected repo GUID %s): %w", newRepo.Id, newRepo.Uri, oldRepo.Guid, err))
	}
	if err != nil && isURIChange {
		return "", fmt.Errorf("failed to access repo at new URI %q: %w", newRepo.Uri, err)
	}
	if err != nil {
		return "", fmt.Errorf("failed to initialize repo %q: %w", newRepo.Id, err)
	}
	zap.S().Debugf("GUID for repo %q is %q from restic", newRepo.Id, guid)
	return guid, validateRepoGUIDOnURIChange(oldRepo, newRepo.Uri, guid)
}

// AddRepo implements POST /v1/config/repo, it includes validation that the repo can be initialized.
func (s *BackrestHandler) AddRepo(ctx context.Context, req *connect.Request[v1.AddRepoRequest]) (*connect.Response[v1.Config], error) {
	if req.Msg.GetRepo() == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("repo is required"))
	}
	newRepo := proto.Clone(req.Msg.GetRepo()).(*v1.Repo)
	newRepo.AutoInitialize = false
	skipInit := req.Msg.GetSkipInit()

	// Single candidate config clone for write-policy check, validation, and I/O.
	currentCfg, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	c, oldRepoPre, err := s.prepareCandidateConfigWithRepo(currentCfg, newRepo)
	if err != nil {
		return nil, err
	}
	c.Modno++
	if err := config.CheckWrite(s.config, currentCfg, c); err != nil {
		return nil, mapConfigError(err)
	}

	if err := validateRepoTransition(oldRepoPre, newRepo, skipInit); err != nil {
		return nil, err
	}
	if err := s.checkEngineAvailable(newRepo); err != nil {
		return nil, err
	}

	// Pre-validate static config fields before running restic init so invalid
	// configs neither create an orphaned repository nor persist as pending.
	if idx := slices.IndexFunc(c.Repos, func(x *v1.Repo) bool { return x.Id == newRepo.Id }); idx != -1 {
		vRepo := proto.Clone(newRepo).(*v1.Repo)
		if skipInit || vRepo.Guid == "" {
			vRepo.Guid = cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
		}
		c.Repos[idx] = vRepo
		err = config.ValidateConfig(c)
		if vi := slices.Index(c.Repos, vRepo); vi != -1 {
			c.Repos[vi] = newRepo
		}
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("validation error: %w", err))
		}
	}

	if err := repo.ValidateRepoPasswordSyntax(newRepo); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("validation error: %w", err))
	}

	if skipInit {
		newRepo.Guid = ""
	} else {
		guid, err := s.resolveRepoGUID(ctx, c, oldRepoPre, newRepo)
		if err != nil {
			return nil, err
		}
		newRepo.Guid = guid
	}

	newRepo.AutoInitialize = false

	// Commit atomically, rejecting concurrent creation/removal or invalid transitions.
	zap.L().Debug("updating config")
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		if idx := slices.IndexFunc(cfg.Repos, func(x *v1.Repo) bool { return x.Id == newRepo.Id }); idx != -1 {
			if oldRepoPre == nil {
				return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("repo %q was concurrently created; please retry", newRepo.Id))
			}
			oldRepo := cfg.Repos[idx]
			if err := validateRepoTransition(oldRepo, newRepo, skipInit); err != nil {
				return nil, err
			}
			if err := validateRepoGUIDOnURIChange(oldRepo, newRepo.Uri, newRepo.Guid); err != nil {
				return nil, err
			}
			cfg.Repos[idx] = newRepo
		} else {
			if oldRepoPre != nil {
				return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("repo %q was concurrently removed; please retry", newRepo.Id))
			}
			cfg.Repos = append(cfg.Repos, newRepo)
		}
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to update config: %w", mapConfigError(err))
	}

	// Synchronously refresh the orchestrator before returning, so cached
	// RepoOrchestrator instances holding an old URI are invalidated immediately
	// and pending/active tasks are reconciled.
	if s.orchestrator != nil {
		if skipInit {
			if err := s.orchestrator.SchedulePendingInitialize(newRepo); err != nil {
				zap.S().Errorf("orchestrator failed to schedule pending initialize after AddRepo: %v", err)
			}
		} else {
			if err := s.orchestrator.RefreshConfig(); err != nil {
				zap.S().Errorf("orchestrator failed to apply config after AddRepo: %v", err)
			}

			// index snapshots for the newly added repository.
			zap.L().Debug("scheduling index snapshots task")
			s.orchestrator.ScheduleTask(tasks.NewOneoffIndexSnapshotsTask(newRepo, time.Now()), tasks.TaskPriorityInteractive+tasks.TaskPriorityIndexSnapshots)
		}
	}

	newConfig, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get newly set config: %w", err)
	}
	zap.L().Debug("done add repo")
	return connect.NewResponse(config.SanitizeForNetwork(newConfig)), nil
}

// validateRepoGUIDOnURIChange verifies that updating an existing repo's URI
// resolves to the same restic repository GUID rather than silently rebinding
// history and plans to a different repository.
func validateRepoGUIDOnURIChange(oldRepo *v1.Repo, newURI, newGUID string) error {
	if oldRepo == nil || oldRepo.Uri == newURI {
		return nil
	}
	if oldRepo.Guid != "" && !config.IsLegacyPlaceholderGUID(oldRepo) && newGUID != oldRepo.Guid {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("repository at %q has GUID %s which does not match existing repo %q (GUID %s); updated URI must point to the same restic repository", newURI, newGUID, oldRepo.Id, oldRepo.Guid))
	}
	return nil
}

func (s *BackrestHandler) RemoveRepo(ctx context.Context, req *connect.Request[v1.RemoveRepoRequest]) (*connect.Response[v1.Config], error) {
	var instanceID string
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		instanceID = cfg.Instance
		cfg.Repos = slices.DeleteFunc(cfg.Repos, func(r *v1.Repo) bool {
			return r.Id == req.Msg.RepoId
		})
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to update config: %w", mapConfigError(err))
	}

	if s.orchestrator != nil {
		defer func() {
			if err := s.orchestrator.RefreshConfig(); err != nil {
				zap.S().Errorf("orchestrator failed to apply config after RemoveRepo: %v", err)
			}
		}()
	}

	// Query for all operations for the repo
	q := oplog.Query{}.SetInstanceID(instanceID).SetRepoID(req.Msg.RepoId)
	var opIDs []int64
	if err := s.oplog.Query(q, func(op *v1.Operation) error {
		opIDs = append(opIDs, op.Id)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to get operations for repo: %w", err)
	}

	// Delete operations referencing the repo from the oplog atomically.
	if len(opIDs) > 0 {
		if err := s.oplog.Delete(opIDs...); err != nil {
			return nil, fmt.Errorf("failed to delete operations: %w", err)
		}
	}

	newConfig, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	return connect.NewResponse(config.SanitizeForNetwork(newConfig)), nil
}

// SetupSftp implements SetupSftp RPC
func (s *BackrestHandler) SetupSftp(ctx context.Context, req *connect.Request[v1.SetupSftpRequest]) (*connect.Response[v1.SetupSftpResponse], error) {
	if config.IsReadOnly(s.config) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, config.ErrConfigReadOnly)
	}
	host := req.Msg.GetHost()
	port := req.Msg.GetPort()
	if err := sftputil.ValidateHostPort(host, port); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	if runtime.GOOS == "windows" {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("automated SFTP setup is not supported on Windows"))
	}

	// 1. Generate key pair (local, always succeeds)
	_, pubBytes, keyPath, err := sftputil.GenerateKey(host, env.SSHDir())
	if err != nil {
		return nil, fmt.Errorf("failed to generate key: %w", err)
	}

	// 2. Resolve host / copy from existing known_hosts / scan remote host key (non-fatal)
	var hostKeyWarning string
	knownHostsPath := filepath.Join(env.SSHDir(), "known_hosts")
	if err := sftputil.AddHostKeyContext(ctx, host, port, env.SSHDir()); err != nil {
		zap.S().Warnf("SFTP host key scan failed for %s: %v", host, err)
		hostKeyWarning = fmt.Sprintf("Could not scan host key (%v). Add the host key to known_hosts manually or ensure the host is reachable.", err)
		knownHostsPath = ""
	}

	return connect.NewResponse(&v1.SetupSftpResponse{
		PublicKey:      string(pubBytes),
		KeyPath:        keyPath,
		KnownHostsPath: knownHostsPath,
		Error:          hostKeyWarning,
	}), nil
}

// ListSnapshots implements POST /v1/snapshots
func (s *BackrestHandler) ListSnapshots(ctx context.Context, req *connect.Request[v1.ListSnapshotsRequest]) (*connect.Response[v1.ResticSnapshotList], error) {
	query := req.Msg
	repo, err := s.orchestrator.GetRepoOrchestrator(query.RepoId)
	if err != nil {
		return nil, s.withRepoLookupCode(query.RepoId, fmt.Errorf("failed to get repo: %w", err))
	}

	var snapshots []*restic.Snapshot
	if query.PlanId != "" {
		var plan *v1.Plan
		plan, err = s.orchestrator.GetPlan(query.PlanId)
		if err != nil {
			return nil, s.withPlanLookupCode(query.PlanId, fmt.Errorf("failed to get plan %q: %w", query.PlanId, err))
		}
		snapshots, err = repo.SnapshotsForPlan(ctx, plan)
	} else {
		snapshots, err = repo.Snapshots(ctx)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list snapshots: %w", err)
	}

	// Transform the snapshots and return them.
	var rs []*v1.ResticSnapshot
	for _, snapshot := range snapshots {
		rs = append(rs, protoutil.SnapshotToProto(snapshot))
	}

	return connect.NewResponse(&v1.ResticSnapshotList{
		Snapshots: rs,
	}), nil
}

func (s *BackrestHandler) ListSnapshotFiles(ctx context.Context, req *connect.Request[v1.ListSnapshotFilesRequest]) (*connect.Response[v1.ListSnapshotFilesResponse], error) {
	query := req.Msg

	repo, err := s.orchestrator.GetRepoOrchestrator(query.RepoId)
	if err != nil {
		return nil, s.withRepoLookupCode(query.RepoId, fmt.Errorf("failed to get repo: %w", err))
	}

	entries, err := repo.ListSnapshotFiles(ctx, query.SnapshotId, query.Path)
	if err != nil {
		return nil, fmt.Errorf("failed to list snapshot files: %w", err)
	}

	return connect.NewResponse(&v1.ListSnapshotFilesResponse{
		Path:    query.Path,
		Entries: entries,
	}), nil
}

// GetOperationEvents implements GET /v1/events/operations
func (s *BackrestHandler) GetOperationEvents(ctx context.Context, req *connect.Request[emptypb.Empty], resp *connect.ServerStream[v1.OperationEvent]) error {
	timer := time.NewTicker(60 * time.Second)
	defer timer.Stop()

	sub := s.oplog.SubscribeWithLimit(100)
	defer s.oplog.Unsubscribe(sub)

	for {
		select {
		case <-timer.C:
			if err := resp.Send(&v1.OperationEvent{
				Event: &v1.OperationEvent_KeepAlive{},
			}); err != nil {
				return err
			}
		case <-ctx.Done():
			return nil
		case _, ok := <-sub.Ready():
			for _, opEv := range sub.Drain() {
				var event *v1.OperationEvent
				switch opEv.Event {
				case oplog.OPERATION_ADDED:
					event = &v1.OperationEvent{
						Event: &v1.OperationEvent_CreatedOperations{
							CreatedOperations: &v1.OperationList{
								Operations: opEv.Ops,
							},
						},
					}
				case oplog.OPERATION_UPDATED:
					event = &v1.OperationEvent{
						Event: &v1.OperationEvent_UpdatedOperations{
							UpdatedOperations: &v1.OperationList{
								Operations: opEv.Ops,
							},
						},
					}
				case oplog.OPERATION_DELETED:
					ids := make([]int64, len(opEv.Ops))
					for i, o := range opEv.Ops {
						ids[i] = o.Id
					}
					event = &v1.OperationEvent{
						Event: &v1.OperationEvent_DeletedOperations{
							DeletedOperations: &types.Int64List{
								Values: ids,
							},
						},
					}
				default:
					zap.L().Error("Unknown event type")
					continue
				}
				if err := resp.Send(event); err != nil {
					return err
				}
			}
			if !ok {
				if sub.Overflowed() {
					return errors.New("event buffer overflow, closing stream for client retry and catchup")
				}
				return nil
			}
		}
	}
}

func (s *BackrestHandler) GetOperations(ctx context.Context, req *connect.Request[v1.GetOperationsRequest]) (*connect.Response[v1.OperationList], error) {
	q, err := protoutil.OpSelectorToQuery(req.Msg.Selector)
	if err != nil {
		return nil, err
	}
	if req.Msg.LastN != 0 {
		q.Reversed = true
		q.Limit = int(req.Msg.LastN)
	}

	var ops []*v1.Operation
	opCollector := func(op *v1.Operation) error {
		ops = append(ops, op)
		return nil
	}
	err = s.oplog.Query(q, opCollector)
	if err != nil {
		return nil, fmt.Errorf("failed to get operations: %w", err)
	}

	slices.SortFunc(ops, func(i, j *v1.Operation) int {
		if i.Id < j.Id {
			return -1
		}
		return 1
	})

	return connect.NewResponse(&v1.OperationList{
		Operations: ops,
	}), nil
}

// scheduleTaskAndWait schedules the task and blocks until it completes or ctx is cancelled, returning the task's error.
func (s *BackrestHandler) scheduleTaskAndWait(ctx context.Context, t tasks.Task, priority int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	errCh := make(chan error, 1)
	if _, err := s.orchestrator.ScheduleTask(t, priority, func(e error) {
		errCh <- e
	}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errCh:
		return err
	}
}

func (s *BackrestHandler) Backup(ctx context.Context, req *connect.Request[v1.BackupRequest]) (*connect.Response[emptypb.Empty], error) {
	plan, err := s.orchestrator.GetPlan(req.Msg.Value)
	if err != nil {
		return nil, s.withPlanLookupCode(req.Msg.Value, err)
	}
	repo, err := s.orchestrator.GetRepo(plan.Repo)
	if err != nil {
		return nil, s.withRepoLookupCode(plan.Repo, err)
	}
	if err := s.scheduleTaskAndWait(ctx, tasks.NewOneoffBackupTask(repo, plan, time.Now(), req.Msg.DryRun), tasks.TaskPriorityInteractive); err != nil {
		return nil, withLookupCode(err)
	}
	return connect.NewResponse(&emptypb.Empty{}), nil
}

func (s *BackrestHandler) Forget(ctx context.Context, req *connect.Request[v1.ForgetRequest]) (*connect.Response[v1.ScheduleTaskResponse], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	at := time.Now()

	repo, err := s.orchestrator.GetRepo(req.Msg.RepoId)
	if err != nil {
		return nil, s.withRepoLookupCode(req.Msg.RepoId, err)
	}

	if req.Msg.PlanId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("must specify repoId and planId and (optionally) snapshotId"))
	}

	var task tasks.Task
	if req.Msg.SnapshotId != "" {
		task = tasks.NewOneoffForgetSnapshotTask(repo, req.Msg.PlanId, 0, at, req.Msg.SnapshotId)
	} else {
		task = tasks.NewOneoffForgetTask(repo, req.Msg.PlanId, 0, at)
	}

	id, err := s.orchestrator.ScheduleTask(task, tasks.TaskPriorityInteractive+tasks.TaskPriorityForget)
	if err != nil {
		return nil, fmt.Errorf("failed to schedule forget task: %w", err)
	}
	return connect.NewResponse(&v1.ScheduleTaskResponse{OperationId: id}), nil
}

func (s *BackrestHandler) DoRepoTask(ctx context.Context, req *connect.Request[v1.DoRepoTaskRequest]) (*connect.Response[v1.ScheduleTaskResponse], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var task tasks.Task

	repo, err := s.orchestrator.GetRepo(req.Msg.RepoId)
	if err != nil {
		return nil, s.withRepoLookupCode(req.Msg.RepoId, err)
	}

	priority := tasks.TaskPriorityInteractive
	switch req.Msg.Task {
	case v1.DoRepoTaskRequest_TASK_CHECK:
		task = tasks.NewCheckTask(repo, tasks.PlanForSystemTasks, true)
	case v1.DoRepoTaskRequest_TASK_PRUNE:
		task = tasks.NewPruneTask(repo, tasks.PlanForSystemTasks, true)
		priority |= tasks.TaskPriorityPrune
	case v1.DoRepoTaskRequest_TASK_FORGET:
		if !protoutil.ScheduleEnabled(repo.GetForgetPolicy().GetSchedule()) || repo.GetForgetPolicy().GetRetention() == nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("repo %q has no enabled forget policy configured", req.Msg.RepoId))
		}
		task = tasks.NewScheduledForgetTask(repo, tasks.PlanForSystemTasks, true)
		priority |= tasks.TaskPriorityForget
	case v1.DoRepoTaskRequest_TASK_STATS:
		task = tasks.NewStatsTask(repo, tasks.PlanForSystemTasks, true)
		priority |= tasks.TaskPriorityStats
	case v1.DoRepoTaskRequest_TASK_INDEX_SNAPSHOTS:
		task = tasks.NewOneoffIndexSnapshotsTask(repo, time.Now())
		priority |= tasks.TaskPriorityIndexSnapshots
	case v1.DoRepoTaskRequest_TASK_UNLOCK:
		task = tasks.NewOneoffUnlockTask(repo, time.Now())
		priority |= tasks.TaskPriorityUnlock
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unknown task %v", req.Msg.Task.String()))
	}

	id, err := s.orchestrator.ScheduleTask(task, priority)
	if err != nil {
		return nil, fmt.Errorf("failed to schedule task: %w", err)
	}
	return connect.NewResponse(&v1.ScheduleTaskResponse{OperationId: id}), nil
}

func resolveRestoreTarget(target string, isWindows bool, getHomeDir func() (string, error), now time.Time) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		homeDir, err := getHomeDir()
		if err != nil || homeDir == "" {
			if err != nil {
				return "", connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("cannot determine home directory for default restore target: %w", err))
			}
			return "", connect.NewError(connect.CodeFailedPrecondition, errors.New("cannot determine home directory for default restore target"))
		}
		defaultName := fmt.Sprintf("restic-restore-%v", now.Format("2006-01-02T15-04-05"))
		if isWindows {
			return strings.TrimRight(homeDir, `\/`) + `\Downloads\` + defaultName, nil
		}
		return path.Join(homeDir, "Downloads", defaultName), nil
	}

	if isWindows {
		target = platformutil.DenormalizeWindowsPath(target)
		if !platformutil.IsWindowsAbsPath(target) {
			return "", connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("restore target %q must be an absolute Windows path with a drive letter or UNC share (e.g. C:\\path)", target))
		}
		target = strings.ReplaceAll(target, "/", `\`)
	}

	return target, nil
}

func (s *BackrestHandler) Restore(ctx context.Context, req *connect.Request[v1.RestoreSnapshotRequest]) (*connect.Response[v1.ScheduleTaskResponse], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.checkRepoNotPending(req.Msg.RepoId); err != nil {
		return nil, err
	}
	now := time.Now()
	target, err := resolveRestoreTarget(req.Msg.Target, runtime.GOOS == "windows", os.UserHomeDir, now)
	if err != nil {
		return nil, err
	}
	req.Msg.Target = target
	req.Msg.Path = strings.TrimSpace(req.Msg.Path)

	if req.Msg.Path == "" {
		req.Msg.Path = "/"
	}
	// prevent restoring to a directory that already exists
	if _, err := os.Stat(req.Msg.Target); err == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("target directory %q already exists", req.Msg.Target))
	}

	repo, err := s.orchestrator.GetRepo(req.Msg.RepoId)
	if err != nil {
		return nil, s.withRepoLookupCode(req.Msg.RepoId, err)
	}

	id, err := s.orchestrator.ScheduleTask(tasks.NewOneoffRestoreTask(repo, req.Msg.PlanId, 0 /* flowID */, now, req.Msg.SnapshotId, req.Msg.Path, req.Msg.Target), tasks.TaskPriorityInteractive+tasks.TaskPriorityDefault)
	if err != nil {
		return nil, fmt.Errorf("failed to schedule restore task: %w", err)
	}

	return connect.NewResponse(&v1.ScheduleTaskResponse{OperationId: id}), nil
}

func (s *BackrestHandler) RunCommand(ctx context.Context, req *connect.Request[v1.RunCommandRequest]) (*connect.Response[v1.RunCommandResponse], error) {
	cfg, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	repo := config.FindRepo(cfg, req.Msg.RepoId)
	if repo == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("repo %q not found", req.Msg.RepoId))
	}
	if repo.GetGuid() == "" {
		return nil, repoPendingError(repo.Id)
	}

	// group commands within the last 24 hours (or 256 operations) into the same flow ID
	var flowID int64
	if s.oplog.Query(oplog.Query{}.
		SetInstanceID(cfg.Instance).
		SetRepoGUID(repo.GetGuid()).
		SetLimit(256).
		SetReversed(true), func(op *v1.Operation) error {
		if op.GetOperationRunCommand() != nil && time.Since(time.UnixMilli(op.UnixTimeStartMs)) < 30*time.Minute {
			flowID = op.FlowId
		}
		return nil
	}) != nil {
		return nil, fmt.Errorf("failed to query operations")
	}

	task := tasks.NewOneoffRunCommandTask(repo, tasks.PlanForSystemTasks, flowID, time.Now(), req.Msg.Command)
	st, err := s.orchestrator.CreateUnscheduledTask(task, time.Now())
	if err != nil {
		return nil, fmt.Errorf("failed to create task: %w", err)
	}
	if err := s.orchestrator.RunTask(context.Background(), st); err != nil {
		return nil, fmt.Errorf("failed to run command: %w", err)
	}

	return connect.NewResponse(&v1.RunCommandResponse{OperationId: st.Op.GetId()}), nil
}

func (s *BackrestHandler) Cancel(ctx context.Context, req *connect.Request[v1.CancelOperationRequest]) (*connect.Response[emptypb.Empty], error) {
	if err := s.orchestrator.CancelOperation(req.Msg.OperationId, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		return nil, err
	}

	return connect.NewResponse(&emptypb.Empty{}), nil
}

func (s *BackrestHandler) ClearHistory(ctx context.Context, req *connect.Request[v1.ClearHistoryRequest]) (*connect.Response[emptypb.Empty], error) {
	var err error
	var ids []int64

	opCollector := func(op *v1.Operation) error {
		if !req.Msg.OnlyFailed || op.Status == v1.OperationStatus_STATUS_ERROR {
			ids = append(ids, op.Id)
		}
		return nil
	}

	q, err := protoutil.OpSelectorToQuery(req.Msg.Selector)
	if err != nil {
		return nil, err
	}
	if err := s.oplog.Query(q, opCollector); err != nil {
		return nil, fmt.Errorf("failed to get operations to delete: %w", err)
	}

	if err := s.oplog.Delete(ids...); err != nil {
		return nil, fmt.Errorf("failed to delete operations: %w", err)
	}

	return connect.NewResponse(&emptypb.Empty{}), err
}

func (s *BackrestHandler) GetLogs(ctx context.Context, req *connect.Request[v1.LogDataRequest], resp *connect.ServerStream[types.BytesValue]) error {
	r, err := s.logStore.Open(req.Msg.Ref)
	if err != nil {
		if errors.Is(err, logstore.ErrLogNotFound) {
			return resp.Send(&types.BytesValue{
				Value: []byte(fmt.Sprintf("file associated with log %v not found, it may have expired.", req.Msg.GetRef())),
			})
		}
		return fmt.Errorf("get log data %v: %w", req.Msg.GetRef(), err)
	}
	return streamLogReader(ctx, r, func(b []byte) error { return resp.Send(&types.BytesValue{Value: b}) })
}

func streamLogReader(ctx context.Context, r io.ReadCloser, send func([]byte) error) error {
	type logRead struct {
		data []byte
		err  error
	}
	done, readCh := make(chan struct{}), make(chan logRead, 1)
	closeReader := sync.OnceFunc(func() { _ = r.Close() })
	stopCancel := context.AfterFunc(ctx, closeReader)
	var wg sync.WaitGroup
	defer func() { stopCancel(); close(done); closeReader(); wg.Wait() }()
	wg.Go(func() {
		defer close(readCh)
		for buf := make([]byte, 4*1024); ; {
			n, err := r.Read(buf)
			if n == 0 && err == nil {
				continue
			}
			select {
			case readCh <- logRead{bytes.Clone(buf[:n]), err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	})
	var pending bytes.Buffer
	flush := func() error {
		if pending.Len() == 0 {
			return nil
		}
		err := send(bytes.Clone(pending.Bytes()))
		pending.Reset()
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := flush(); err != nil {
				return err
			}
		case res, ok := <-readCh:
			if !ok || res.err != nil {
				if ctx.Err() != nil {
					return nil
				}
				pending.Write(res.data)
				if err := flush(); err != nil {
					return err
				}
				if res.err != nil && !errors.Is(res.err, io.EOF) {
					return fmt.Errorf("failed to read log data: %w", res.err)
				}
				return nil
			}
			if pending.Write(res.data); pending.Len() > 128*1024 {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
}

func (s *BackrestHandler) GeneratePairingToken(ctx context.Context, req *connect.Request[v1.GeneratePairingTokenRequest]) (*connect.Response[v1.GeneratePairingTokenResponse], error) {
	for _, perm := range req.Msg.Permissions {
		if perm.Type == v1.Multihost_Permission_PERMISSION_UNKNOWN {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("pairing token permission type must not be PERMISSION_UNKNOWN"))
		}
		if _, ok := v1.Multihost_Permission_Type_name[int32(perm.Type)]; !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unknown pairing token permission type %d", perm.Type))
		}
	}
	if _, err := permissions.NewPermissionSet(req.Msg.Permissions); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid pairing token permissions: %w", err))
	}

	// Generate the one-time secret before taking the lock.
	secret, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		return nil, fmt.Errorf("failed to generate pairing secret: %w", err)
	}

	now := time.Now().Unix()
	var expiresAt int64
	if req.Msg.TtlSeconds > 0 {
		expiresAt = now + req.Msg.TtlSeconds
	}

	var tokenStr string
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		if cfg.Instance == "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("instance name must be set before generating pairing tokens"))
		}

		identity := cfg.GetMultihost().GetIdentity()
		if identity == nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("multihost identity must be configured before generating pairing tokens"))
		}
		keyID := identity.Keyid
		if keyID == "" {
			pk, err := config.ResolvePrivateKey(identity)
			if err != nil {
				return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("resolve multihost identity: %w", err))
			}
			keyID = pk.KeyID()
		}

		cfg.Multihost.PairingTokens = append(cfg.Multihost.PairingTokens, &v1.Multihost_PairingToken{
			Secret:        secret,
			Label:         req.Msg.Label,
			CreatedAtUnix: now,
			ExpiresAtUnix: expiresAt,
			MaxUses:       req.Msg.MaxUses,
			Uses:          0,
			Permissions:   req.Msg.Permissions,
		})
		cfg.Modno++

		tokenStr = cryptoutil.FormatPairingToken(keyID, secret, cfg.Instance)
		return cfg, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to save pairing token: %w", mapConfigError(err))
	}

	return connect.NewResponse(&v1.GeneratePairingTokenResponse{
		Token: tokenStr,
	}), nil
}

const maxPlanPauseDuration = 30 * 24 * time.Hour

// PausePlan sets or clears an in-memory scheduled-backup pause for a plan.
func (s *BackrestHandler) PausePlan(ctx context.Context, req *connect.Request[v1.PausePlanRequest]) (*connect.Response[v1.RuntimeState], error) {
	planID := strings.TrimSpace(req.Msg.GetPlanId())
	if planID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("plan_id is required"))
	}
	secs := req.Msg.GetDurationSeconds()
	maxSecs := int64(maxPlanPauseDuration / time.Second)
	if secs > maxSecs {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("duration_seconds must not exceed %d", maxSecs))
	}
	if s.orchestrator == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("orchestrator not available"))
	}

	var dur time.Duration
	if secs > 0 {
		dur = time.Duration(secs) * time.Second
	}
	state, err := s.orchestrator.PausePlan(planID, dur)
	if err != nil {
		return nil, s.withPlanLookupCode(planID, err)
	}
	return connect.NewResponse(state), nil
}

// GetRuntimeState returns ephemeral in-memory server state including active plan pauses, server clock, and timezone.
func (s *BackrestHandler) GetRuntimeState(ctx context.Context, req *connect.Request[emptypb.Empty]) (*connect.Response[v1.RuntimeState], error) {
	if s.orchestrator == nil {
		return connect.NewResponse(orchestrator.BuildRuntimeState(time.Now(), nil)), nil
	}
	return connect.NewResponse(s.orchestrator.RuntimeState()), nil
}

// TestHook sends a test message using the provided notification hook configuration.
//
// Only notification hooks are permitted; destructive/exec hook types (Docker,
// Command, Webhook) are rejected. Because the hook comes from the request rather
// than the stored config, it is refused when the config is read-only (external
// config mode).
func (s *BackrestHandler) TestHook(ctx context.Context, req *connect.Request[v1.Hook]) (*connect.Response[emptypb.Empty], error) {
	if config.IsReadOnly(s.config) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, config.ErrConfigReadOnly)
	}
	if s.orchestrator == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("orchestrator not initialized"))
	}
	hook := req.Msg
	if hook == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("hook is required"))
	}

	switch hook.Action.(type) {
	case *v1.Hook_ActionDiscord,
		*v1.Hook_ActionGotify,
		*v1.Hook_ActionSlack,
		*v1.Hook_ActionShoutrrr,
		*v1.Hook_ActionHealthchecks,
		*v1.Hook_ActionTelegram:
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unsupported hook type for test"))
	}

	handler, err := hooktypes.DefaultRegistry().GetHandler(hook)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unknown hook type: %w", err))
	}

	event := v1.Hook_CONDITION_SNAPSHOT_SUCCESS
	if len(hook.Conditions) > 0 {
		event = hook.Conditions[0]
		if event == v1.Hook_CONDITION_UNKNOWN {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("hook condition cannot be CONDITION_UNKNOWN"))
		}
	}

	// Healthchecks.io maps start/error conditions to /start and /fail pings.
	// Force CONDITION_SNAPSHOT_END so test notifications hit /log instead of paging /fail.
	if _, ok := hook.Action.(*v1.Hook_ActionHealthchecks); ok {
		event = v1.Hook_CONDITION_SNAPSHOT_END
	}

	vars := tasks.HookVars{
		Task:          "test hook",
		Event:         event,
		Repo:          &v1.Repo{Id: "test-repo", Guid: "test-guid"},
		Plan:          &v1.Plan{Id: "test-plan", Repo: "test-repo", Paths: []string{"/test/path"}},
		SnapshotId:    "00000000",
		SnapshotStats: &restic.BackupProgressEntry{},
		CurTime:       time.Now(),
		Duration:      0,
	}
	if protoutil.IsErrorCondition(event) {
		vars.Error = "test error"
	}

	testTask := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskName: "test hook",
			TaskType: "test",
		},
		Do: func(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error { return nil },
	}
	runner := orchestrator.NewReadOnlyTaskRunner(s.orchestrator, testTask)

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ctx = orchestratorlogging.ContextWithWriter(ctx, io.Discard)
	if err := handler.Execute(ctx, hook, vars, runner.Logger(ctx), event); err != nil {
		return nil, fmt.Errorf("failed to execute test hook: %w", err)
	}

	return connect.NewResponse(&emptypb.Empty{}), nil
}

func repoPendingError(repoID string) error {
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("repository %q is pending initialization", repoID))
}

func (s *BackrestHandler) checkRepoNotPending(repoID string) error {
	if s.config == nil || repoID == "" {
		return nil
	}
	cfg, err := s.config.Get()
	if err != nil {
		return nil
	}
	if r := config.FindRepo(cfg, repoID); r != nil && r.GetGuid() == "" {
		return repoPendingError(r.Id)
	}
	return nil
}

func (s *BackrestHandler) checkPlanRepoNotPending(planID string) error {
	if s.config == nil || planID == "" {
		return nil
	}
	cfg, err := s.config.Get()
	if err != nil {
		return nil
	}
	plan := config.FindPlan(cfg, planID)
	if plan == nil {
		return nil
	}
	if r := config.FindRepo(cfg, plan.Repo); r != nil && r.GetGuid() == "" {
		return repoPendingError(r.Id)
	}
	return nil
}

func (s *BackrestHandler) withRepoLookupCode(repoID string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, orchestrator.ErrRepoNotFound) {
		if pendingErr := s.checkRepoNotPending(repoID); pendingErr != nil {
			return pendingErr
		}
	}
	return withLookupCode(err)
}

func (s *BackrestHandler) withPlanLookupCode(planID string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, orchestrator.ErrPlanNotFound) {
		if pendingErr := s.checkPlanRepoNotPending(planID); pendingErr != nil {
			return pendingErr
		}
	}
	return withLookupCode(err)
}

// withLookupCode tags err with connect.CodeNotFound when it stems from a missing
// repo or plan lookup (orchestrator.ErrRepoNotFound / ErrPlanNotFound), preserving
// the original message. Other errors are returned unchanged.
func withLookupCode(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, orchestrator.ErrRepoNotFound) || errors.Is(err, orchestrator.ErrPlanNotFound) {
		return connect.NewError(connect.CodeNotFound, err)
	}
	return err
}
