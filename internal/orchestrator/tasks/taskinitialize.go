package tasks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

const (
	initializeTimeout = 30 * time.Second

	// DefaultInitializeRetryBackoff is the initial retry delay for pending repository initialization.
	DefaultInitializeRetryBackoff = 15 * time.Second
	// DefaultInitializeMaxBackoff is the maximum retry delay for pending repository initialization.
	DefaultInitializeMaxBackoff = 15 * time.Minute
)

func NewOneoffInitializeTask(repo *v1.Repo, at time.Time) Task {
	return &GenericOneoffTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeInitialize,
			TaskName:   fmt.Sprintf("initialize repo %q", repo.Id),
			TaskRepo:   repo,
			TaskPlanID: PlanForSystemTasks,
			TaskScope:  v1.Hook_SCOPE_TASK,
		},
		RunAt: at,
		ProtoOp: &v1.Operation{
			Op: &v1.Operation_OperationInitialize{
				OperationInitialize: &v1.OperationInitialize{
					RepositoryUri: repo.GetUri(),
				},
			},
		},
		Do: func(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
			return initializeHelper(ctx, st, runner)
		},
	}
}

type initializeAttemptOpts struct {
	repoCfg    *v1.Repo
	allowInit  bool
	commitGUID bool
}

func initializeHelper(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	return runInitializeAttempt(ctx, 0, st, runner, initializeAttemptOpts{
		repoCfg:   st.Task.Repo(),
		allowInit: true,
	})
}

func recordInitializeFailure(runner TaskRunner, op *v1.Operation, repoURI string, err error) {
	if op == nil {
		return
	}
	code, msg := restic.ExtractErrorDetails(err)
	opInit := ensureOperationInitialize(op)
	opInit.Action = v1.OperationInitialize_ACTION_UNKNOWN
	opInit.RepositoryId = ""
	opInit.RepositoryUri = repoURI
	opInit.ErrorCode = int32(code)
	opInit.ErrorMessage = msg
	if op.GetId() != 0 {
		_ = runner.UpdateOperation(op)
	}
}

func runInitializeAttempt(
	parentCtx context.Context,
	stepTimeout time.Duration,
	st ScheduledTask,
	runner TaskRunner,
	opts initializeAttemptOpts,
) error {
	repoID := st.Task.RepoID()
	if opts.repoCfg != nil && opts.repoCfg.GetId() != "" {
		repoID = opts.repoCfg.GetId()
	}
	repoURI := opts.repoCfg.GetUri()

	if st.Op != nil {
		opInit := ensureOperationInitialize(st.Op)
		opInit.RepositoryUri = repoURI
	}

	fail := func(err error) error {
		if parentCtx.Err() == nil {
			recordInitializeFailure(runner, st.Op, repoURI, err)
		}
		return err
	}

	rorch, err := runner.RepoOrchestratorFor(opts.repoCfg)
	if err != nil {
		return fail(fmt.Errorf("couldn't get repo %q: %w", repoID, err))
	}

	withStepTimeout := func() (context.Context, context.CancelFunc) {
		if stepTimeout > 0 {
			return context.WithTimeout(parentCtx, stepTimeout)
		}
		return parentCtx, func() {}
	}

	var action v1.OperationInitialize_Action
	existsCtx, cancelExists := withStepTimeout()
	existsErr := rorch.Exists(existsCtx)
	cancelExists()
	switch {
	case existsErr == nil:
		action = v1.OperationInitialize_ACTION_CONNECTED_EXISTING
	case errors.Is(existsErr, restic.ErrRepoNotFound):
		if !opts.allowInit {
			return fail(fmt.Errorf("repository not found at %q (auto-initialize disabled)", repoURI))
		}
		initCtx, cancelInit := withStepTimeout()
		defer cancelInit()
		if st.Op != nil {
			opInit := ensureOperationInitialize(st.Op)
			if err := runWithOutputLogref(runner, st.Op, func(id string) {
				opInit.OutputLogref = id
			}, func(writer io.Writer) error {
				if err := rorch.Init(initCtx, writer); err != nil {
					return fmt.Errorf("initialize repo %q: %w", repoID, err)
				}
				return nil
			}); err != nil {
				return fail(err)
			}
		} else if err := rorch.Init(initCtx, io.Discard); err != nil {
			return fail(fmt.Errorf("initialize repo %q: %w", repoID, err))
		}
		action = v1.OperationInitialize_ACTION_INITIALIZED
	default:
		// Never run init on non-ErrRepoNotFound probe errors (offline NAS,
		// wrong password, SFTP timeout, S3 403, untrusted host key).
		return fail(existsErr)
	}

	guid, err := rorch.RepoGUID()
	if err != nil {
		return fail(fmt.Errorf("get repo %q guid: %w", repoID, err))
	}
	if guid == "" {
		return fail(fmt.Errorf("get repo %q guid: empty guid", repoID))
	}

	var prevGUID, prevMsg string
	if st.Op != nil {
		prevGUID = st.Op.RepoGuid
		prevMsg = st.Op.DisplayMessage
		opInit := ensureOperationInitialize(st.Op)
		opInit.Action = action
		opInit.RepositoryId = guid
		opInit.RepositoryUri = repoURI
		opInit.ErrorCode = 0
		opInit.ErrorMessage = ""
		st.Op.RepoGuid = guid
		st.Op.DisplayMessage = ""
		if st.Op.GetId() != 0 {
			if err := runner.UpdateOperation(st.Op); err != nil {
				st.Op.RepoGuid = prevGUID
				st.Op.DisplayMessage = prevMsg
				return fail(fmt.Errorf("update operation: %w", err))
			}
		}
	}

	if opts.commitGUID {
		committed, newlyInitialized, err := runner.CommitRepoGUID(opts.repoCfg.GetId(), repoURI, guid)
		if err != nil {
			if st.Op != nil {
				st.Op.RepoGuid = prevGUID
				st.Op.DisplayMessage = prevMsg
				if errors.Is(err, TaskCancelledError{}) || parentCtx.Err() != nil {
					opInit := ensureOperationInitialize(st.Op)
					opInit.Action = v1.OperationInitialize_ACTION_UNKNOWN
					opInit.RepositoryId = ""
					opInit.ErrorCode = 0
					opInit.ErrorMessage = ""
					if st.Op.GetId() != 0 {
						_ = runner.UpdateOperation(st.Op)
					}
				} else {
					recordInitializeFailure(runner, st.Op, repoURI, err)
				}
			}
			return err
		}
		if newlyInitialized && committed != nil {
			if schedErr := runner.ScheduleTask(
				NewOneoffIndexSnapshotsTask(committed, time.Now()),
				TaskPriorityInteractive+TaskPriorityIndexSnapshots,
			); schedErr != nil && parentCtx.Err() == nil {
				runner.Logger(parentCtx).Warn(
					"failed to schedule snapshot index for reconciled repo",
					zap.String("repo", committed.GetId()),
					zap.Error(schedErr),
				)
			}
		}
	}

	return nil
}

func ensureOperationInitialize(op *v1.Operation) *v1.OperationInitialize {
	if op == nil {
		return nil
	}
	opInit := op.GetOperationInitialize()
	if opInit == nil {
		opInit = &v1.OperationInitialize{}
		op.Op = &v1.Operation_OperationInitialize{OperationInitialize: opInit}
	}
	return opInit
}

func exponentialBackoff(initial, maxBackoff time.Duration) RetryBackoffPolicy {
	if initial <= 0 {
		initial = DefaultInitializeRetryBackoff
	}
	if maxBackoff <= 0 {
		maxBackoff = DefaultInitializeMaxBackoff
	}
	if maxBackoff < initial {
		maxBackoff = initial
	}
	return func(attempt int) time.Duration {
		if attempt <= 1 {
			return initial
		}
		d := initial
		for i := 1; i < attempt; i++ {
			if d > maxBackoff-d {
				return maxBackoff
			}
			d += d
		}
		return d
	}
}

type pendingInitializeTask struct {
	BaseTask
	allowInit      bool
	initialBackoff time.Duration
	maxBackoff     time.Duration
}

var _ Task = &pendingInitializeTask{}

// NewPendingInitializeTask creates a self-retrying TaskTypeInitialize task for a
// pending repository (Guid == "") or legacy placeholder GUID repo. It probes
// Exists() first, optionally runs Init() when allowInit is true and Exists()
// returns restic.ErrRepoNotFound, persists the discovered GUID via
// TaskRunner.CommitRepoGUID (scheduling snapshot indexing for newly initialized
// repos), and returns *TaskRetryError with exponential backoff on retryable errors.
func NewPendingInitializeTask(
	repo *v1.Repo,
	allowInit bool,
	initialBackoff, maxBackoff time.Duration,
) Task {
	var repoCopy *v1.Repo
	var repoID string
	if repo != nil {
		repoCopy = proto.Clone(repo).(*v1.Repo)
		repoID = repoCopy.GetId()
	}
	if initialBackoff <= 0 {
		initialBackoff = DefaultInitializeRetryBackoff
	}
	if maxBackoff <= 0 {
		maxBackoff = DefaultInitializeMaxBackoff
	}
	return &pendingInitializeTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeInitialize,
			TaskName:   fmt.Sprintf("initialize repo %q", repoID),
			TaskRepo:   repoCopy,
			TaskPlanID: PlanForSystemTasks,
			TaskScope:  v1.Hook_SCOPE_TASK,
		},
		allowInit:      allowInit,
		initialBackoff: initialBackoff,
		maxBackoff:     maxBackoff,
	}
}

func (t *pendingInitializeTask) Next(now time.Time, _ ScheduleContext) (ScheduledTask, error) {
	return ScheduledTask{
		RunAt: now,
		Op: &v1.Operation{
			Op: &v1.Operation_OperationInitialize{
				OperationInitialize: &v1.OperationInitialize{
					RepositoryUri: t.Repo().GetUri(),
				},
			},
		},
	}, nil
}

func (t *pendingInitializeTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	return t.runPendingInitialize(ctx, st, runner)
}

func (t *pendingInitializeTask) runPendingInitialize(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	repoCfg := t.Repo()
	if repoCfg == nil {
		return errors.New("initialize task has nil repo")
	}

	backoff := exponentialBackoff(t.initialBackoff, t.maxBackoff)
	err := runInitializeAttempt(ctx, initializeTimeout, st, runner, initializeAttemptOpts{
		repoCfg:    repoCfg,
		allowInit:  t.allowInit,
		commitGUID: true,
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, TaskCancelledError{}) {
		return err
	}
	return &TaskRetryError{
		Err:     err,
		Backoff: backoff,
	}
}
