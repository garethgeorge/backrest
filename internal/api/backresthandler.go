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
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator"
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

// WithDockerProvider attaches a DockerProvider used by ListDockerContainers and GetStateEvents.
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

// GetCapabilities implements v1.Backrest.GetCapabilities.
func (s *BackrestHandler) GetCapabilities(ctx context.Context, req *connect.Request[emptypb.Empty]) (*connect.Response[v1.CapabilitiesResponse], error) {
	var resp *v1.CapabilitiesResponse
	if s.orchestrator != nil {
		resp = s.orchestrator.Capabilities()
	} else {
		resp = repo.NewEngineRegistry().Capabilities()
	}
	resp.ConfigReadOnly = config.IsReadOnly(s.config)
	return connect.NewResponse(resp), nil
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

// AddRepo implements POST /v1/config/repo, it includes validation that the repo can be initialized.
func (s *BackrestHandler) AddRepo(ctx context.Context, req *connect.Request[v1.AddRepoRequest]) (*connect.Response[v1.Config], error) {
	if req.Msg.GetRepo() == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("repo is required"))
	}
	newRepo := proto.Clone(req.Msg.GetRepo()).(*v1.Repo)
	newRepo.AutoInitialize = false
	skipInit := req.Msg.GetSkipInit()

	// Pre-check write policy before running slow subprocess/network I/O.
	currentCfg, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	candidate := proto.Clone(currentCfg).(*v1.Config)
	if idx := slices.IndexFunc(candidate.Repos, func(x *v1.Repo) bool { return x.Id == newRepo.Id }); idx != -1 {
		candidate.Repos[idx] = newRepo
	} else {
		candidate.Repos = append(candidate.Repos, newRepo)
	}
	candidate.Modno++
	if err := config.CheckWrite(s.config, currentCfg, candidate); err != nil {
		return nil, mapConfigError(err)
	}

	// Perform validation and (unless skip_init is set) slow restic I/O against a
	// candidate config BEFORE committing any config mutation. This avoids
	// clobbering concurrent updates during the I/O window: the actual config
	// mutation is applied atomically via s.config.Transform below.
	c, oldRepoPre, err := s.prepareCandidateConfigWithRepo(currentCfg, newRepo)
	if err != nil {
		return nil, err
	}

	if skipInit && oldRepoPre != nil && oldRepoPre.Guid != "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("cannot skip initialization for already-initialized repo %q", newRepo.Id))
	}

	if oldRepoPre != nil && oldRepoPre.Guid != "" && repo.EngineFromProto(oldRepoPre) != repo.EngineFromProto(newRepo) {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("cannot change engine for existing repo %q", newRepo.Id))
	}

	if err := s.checkEngineAvailable(newRepo); err != nil {
		return nil, err
	}

	// Pre-validate static config fields before running restic init so invalid
	// configs neither create an orphaned repository nor persist as pending.
	validationCfg := proto.Clone(c).(*v1.Config)
	if idx := slices.IndexFunc(validationCfg.Repos, func(x *v1.Repo) bool { return x.Id == newRepo.Id }); idx != -1 {
		if skipInit || validationCfg.Repos[idx].Guid == "" {
			validationCfg.Repos[idx].Guid = cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
		}
		validationCfg.Repos[idx].AutoInitialize = false
	}
	if err := config.ValidateConfig(validationCfg); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("validation error: %w", err))
	}

	if err := repo.ValidateRepoPasswordSyntax(newRepo); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("validation error: %w", err))
	}

	if skipInit {
		newRepo.Guid = ""
	} else {
		// Instantiate the repo orchestrator (expanding secrets and validating
		// engine-specific flags/config) before probing or initializing the repo.
		r, err := s.newRepoOrchestrator(c, newRepo)
		if err != nil {
			return nil, err
		}
		if err := repo.ValidateRepoPassword(newRepo); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("validation error: %w", err))
		}

		// When changing the URI of an already-initialized repo, verify an existing
		// restic repository is reachable at the new URI rather than running Init
		// (which would silently create a brand-new empty repo at a typoed/unmounted path).
		isURIChange := oldRepoPre != nil && oldRepoPre.Uri != newRepo.Uri && oldRepoPre.Guid != ""
		var guid string
		if s.orchestrator != nil {
			guid, err = s.orchestrator.EnsureRepoInitialized(ctx, newRepo, !isURIChange, oldRepoPre == nil)
		} else {
			if err = r.Exists(ctx); errors.Is(err, restic.ErrRepoNotFound) && !isURIChange {
				err = r.Init(ctx, nil)
			}
			if err == nil {
				guid, err = r.RepoGUID()
			}
		}
		if err != nil {
			if isURIChange {
				if errors.Is(err, restic.ErrRepoNotFound) {
					return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("cannot update URI for repo %q: no existing restic repository found at %q (expected repo GUID %s): %w", newRepo.Id, newRepo.Uri, oldRepoPre.Guid, err))
				}
				return nil, fmt.Errorf("failed to access repo at new URI %q: %w", newRepo.Uri, err)
			}
			return nil, fmt.Errorf("failed to initialize repo %q: %w", newRepo.Id, err)
		}
		zap.S().Debugf("GUID for repo %q is %q from restic", newRepo.Id, guid)

		if err := validateRepoGUIDOnURIChange(oldRepoPre, newRepo.Uri, guid); err != nil {
			return nil, err
		}

		newRepo.Guid = guid
	}

	newRepo.AutoInitialize = false

	// Commit the config mutation atomically. Re-upsert the repo into the CURRENT
	// config (not the pre-I/O snapshot) so a concurrent update during restic I/O
	// is preserved, and re-check GUID/engine invariants against concurrent
	// initialization by background InitializeTask.
	zap.L().Debug("updating config")
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		if idx := slices.IndexFunc(cfg.Repos, func(x *v1.Repo) bool { return x.Id == newRepo.Id }); idx != -1 {
			oldRepo := cfg.Repos[idx]
			if skipInit && oldRepo.Guid != "" {
				return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("cannot skip initialization for already-initialized repo %q", newRepo.Id))
			}
			if oldRepo.Guid != "" && repo.EngineFromProto(oldRepo) != repo.EngineFromProto(newRepo) {
				return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("cannot change engine for existing repo %q", newRepo.Id))
			}
			if err := validateRepoGUIDOnURIChange(oldRepo, newRepo.Uri, newRepo.Guid); err != nil {
				return nil, err
			}
			cfg.Repos[idx] = newRepo
		} else {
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

	// Query for all operations for the repo
	q := oplog.Query{}.SetInstanceID(instanceID).SetRepoID(req.Msg.RepoId)
	var opIDs []int64
	if err := s.oplog.Query(q, func(op *v1.Operation) error {
		opIDs = append(opIDs, op.Id)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to get operations for repo: %w", err)
	}

	// Delete operations referencing the repo from the oplog in batches
	for len(opIDs) > 0 {
		batchSize := min(256, len(opIDs))
		if err := s.oplog.Delete(opIDs[:batchSize]...); err != nil {
			return nil, fmt.Errorf("failed to delete operations: %w", err)
		}
		opIDs = opIDs[batchSize:]
	}

	if s.orchestrator != nil {
		if err := s.orchestrator.RefreshConfig(); err != nil {
			zap.S().Errorf("orchestrator failed to apply config after RemoveRepo: %v", err)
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
	errChan := make(chan error, 1)
	events := make(chan *v1.OperationEvent, 100)

	timer := time.NewTicker(60 * time.Second)
	defer timer.Stop()

	callback := func(ops []*v1.Operation, eventType oplog.OperationEvent) {
		var event *v1.OperationEvent
		switch eventType {
		case oplog.OPERATION_ADDED:
			event = &v1.OperationEvent{
				Event: &v1.OperationEvent_CreatedOperations{
					CreatedOperations: &v1.OperationList{
						Operations: ops,
					},
				},
			}
		case oplog.OPERATION_UPDATED:
			event = &v1.OperationEvent{
				Event: &v1.OperationEvent_UpdatedOperations{
					UpdatedOperations: &v1.OperationList{
						Operations: ops,
					},
				},
			}
		case oplog.OPERATION_DELETED:
			ids := make([]int64, len(ops))
			for i, o := range ops {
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
		}

		select {
		case events <- event:
		default:
			select {
			case errChan <- errors.New("event buffer overflow, closing stream for client retry and catchup"):
			default:
			}
		}
	}

	s.oplog.Subscribe(oplog.SelectAll, &callback)
	defer func() {
		if err := s.oplog.Unsubscribe(&callback); err != nil {
			zap.L().Error("failed to unsubscribe from oplog", zap.Error(err))
		}
	}()

	for {
		select {
		case <-timer.C:
			if err := resp.Send(&v1.OperationEvent{
				Event: &v1.OperationEvent_KeepAlive{},
			}); err != nil {
				return err
			}
		case err := <-errChan:
			return err
		case <-ctx.Done():
			return nil
		case event := <-events:
			if err := resp.Send(event); err != nil {
				return err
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

func (s BackrestHandler) DoRepoTask(ctx context.Context, req *connect.Request[v1.DoRepoTaskRequest]) (*connect.Response[v1.ScheduleTaskResponse], error) {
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
		if repo.GetForgetPolicy() == nil {
			return nil, fmt.Errorf("repo %q has no forget policy configured", req.Msg.RepoId)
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
	// prevent restoring to a directory that already exists, unless the
	// caller opted in to restoring into it
	if info, err := os.Stat(req.Msg.Target); err == nil {
		if !req.Msg.AllowExistingTarget {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("target directory %q already exists", req.Msg.Target))
		}
		if !info.IsDir() {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("target %q exists and is not a directory", req.Msg.Target))
		}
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
	st, err := s.orchestrator.CreateUnscheduledTask(task, tasks.TaskPriorityInteractive, time.Now())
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
			resp.Send(&types.BytesValue{
				Value: []byte(fmt.Sprintf("file associated with log %v not found, it may have expired.", req.Msg.GetRef())),
			})
			return nil
		}
		return fmt.Errorf("get log data %v: %w", req.Msg.GetRef(), err)
	}
	go func() {
		<-ctx.Done()
		r.Close()
	}()

	var errChan = make(chan error, 1)
	var sendChan = make(chan []byte, 1)
	var buffer bytes.Buffer
	var bufferMu sync.Mutex

	go func() {
		data := make([]byte, 4*1024)
		for {
			n, err := r.Read(data)
			if n == 0 {
				break
			} else if err != nil && err != io.EOF {
				errChan <- fmt.Errorf("failed to read log data: %w", err)
				close(errChan)
				break
			}
			bufferMu.Lock()
			buffer.Write(data[:n])
			if buffer.Len() > 128*1024 {
				sendChan <- bytes.Clone(buffer.Bytes())
				buffer.Reset()
			}
			bufferMu.Unlock()
		}

		if buffer.Len() > 0 {
			bufferMu.Lock()
			sendChan <- bytes.Clone(buffer.Bytes())
			buffer.Reset()
			bufferMu.Unlock()
		}
		close(sendChan)
	}()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case data, ok := <-sendChan:
			if !ok {
				return nil
			}
			if err := resp.Send(&types.BytesValue{Value: data}); err != nil {
				return err
			}
		case err := <-errChan:
			return err
		case <-ticker.C:
			bufferMu.Lock()
			if buffer.Len() > 0 {
				if err := resp.Send(&types.BytesValue{Value: bytes.Clone(buffer.Bytes())}); err != nil {
					bufferMu.Unlock()
					return err
				}
				buffer.Reset()
			}
			bufferMu.Unlock()
		}
	}

}

func (s *BackrestHandler) GetDownloadURL(ctx context.Context, req *connect.Request[v1.GetDownloadURLRequest]) (*connect.Response[types.StringValue], error) {
	op, err := s.oplog.Get(req.Msg.OpId)
	if err != nil {
		if errors.Is(err, oplog.ErrNotExist) {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("failed to get operation %v: %w", req.Msg.OpId, err))
		}
		return nil, fmt.Errorf("failed to get operation %v: %w", req.Msg.OpId, err)
	}

	var opType string
	switch op.Op.(type) {
	case *v1.Operation_OperationIndexSnapshot:
		opType = "snapshot"
	case *v1.Operation_OperationRestore:
		opType = "restore"
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("operation %v is not a restore or snapshot operation", req.Msg.OpId))
	}

	token, err := signDownloadToken(DownloadTokenPayload{
		OpID:     op.Id,
		Type:     opType,
		FilePath: req.Msg.FilePath,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to generate token: %w", err)
	}
	return connect.NewResponse(&types.StringValue{
		Value: fmt.Sprintf("./download/%s/", token),
	}), nil
}

func (s *BackrestHandler) PathAutocomplete(ctx context.Context, path *connect.Request[types.StringValue]) (*connect.Response[types.StringList], error) {
	ents, err := os.ReadDir(path.Msg.Value)
	if errors.Is(err, os.ErrNotExist) {
		return connect.NewResponse(&types.StringList{}), nil
	} else if err != nil {
		return nil, err
	}

	var paths []string
	for _, ent := range ents {
		paths = append(paths, ent.Name())
	}

	return connect.NewResponse(&types.StringList{Values: paths}), nil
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

func (s *BackrestHandler) ListDockerContainers(ctx context.Context, req *connect.Request[v1.ListDockerContainersRequest]) (*connect.Response[v1.ListDockerContainersResponse], error) {
	if s.dockerProvider == nil {
		return connect.NewResponse(&v1.ListDockerContainersResponse{
			Available: false,
		}), nil
	}
	return connect.NewResponse(s.dockerProvider.ListContainers(ctx, req.Msg.GetForceRefresh())), nil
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
