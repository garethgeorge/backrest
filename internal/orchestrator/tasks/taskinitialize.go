package tasks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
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
		},
		RunAt: at,
		ProtoOp: &v1.Operation{
			Op: &v1.Operation_OperationInitialize{
				OperationInitialize: &v1.OperationInitialize{},
			},
		},
		Do: func(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
			return NotifyError(ctx, runner, st.Task.Name(), initializeHelper(ctx, st, runner))
		},
	}
}

func initializeHelper(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	repo, err := runner.GetRepoOrchestrator(st.Task.RepoID())
	if err != nil {
		return fmt.Errorf("couldn't get repo %q: %w", st.Task.RepoID(), err)
	}

	opInit := ensureOperationInitialize(st.Op)

	if err := runWithOutputLogref(runner, st.Op, func(id string) {
		opInit.OutputLogref = id
	}, func(writer io.Writer) error {
		if err := repo.Init(ctx, writer); err != nil {
			return fmt.Errorf("initialize repo %q: %w", st.Task.RepoID(), err)
		}
		return nil
	}); err != nil {
		return err
	}

	guid, err := repo.RepoGUID()
	if err != nil {
		return fmt.Errorf("get repo %q guid: %w", st.Task.RepoID(), err)
	}
	if guid == "" {
		return fmt.Errorf("get repo %q guid: empty guid", st.Task.RepoID())
	}
	st.Op.RepoGuid = guid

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
	onResolved     func(ctx context.Context, repoID, uri, guid string) error
	didSchedule    bool
}

var _ Task = &pendingInitializeTask{}

// NewPendingInitializeTask creates a self-retrying TaskTypeInitialize task for a
// pending repository (Guid == ""). It probes Exists() first, optionally runs
// Init() when allowInit is true and Exists() returns restic.ErrRepoNotFound,
// persists the discovered GUID via onResolved, and returns *TaskRetryError with
// exponential backoff on transient/retryable errors.
func NewPendingInitializeTask(
	repo *v1.Repo,
	allowInit bool,
	initialBackoff, maxBackoff time.Duration,
	onResolved func(ctx context.Context, repoID, uri, guid string) error,
) Task {
	var repoCopy *v1.Repo
	var repoID string
	if repo != nil {
		repoCopy = proto.Clone(repo).(*v1.Repo)
		repoID = repoCopy.GetId()
	}
	return &pendingInitializeTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeInitialize,
			TaskName:   fmt.Sprintf("initialize repo %q", repoID),
			TaskRepo:   repoCopy,
			TaskPlanID: PlanForSystemTasks,
		},
		allowInit:      allowInit,
		initialBackoff: initialBackoff,
		maxBackoff:     maxBackoff,
		onResolved:     onResolved,
	}
}

func (t *pendingInitializeTask) Next(now time.Time, runner TaskRunner) (ScheduledTask, error) {
	if t.didSchedule {
		return NeverScheduledTask, nil
	}
	t.didSchedule = true

	return ScheduledTask{
		RunAt: now,
		Op: &v1.Operation{
			Op: &v1.Operation_OperationInitialize{
				OperationInitialize: &v1.OperationInitialize{},
			},
		},
	}, nil
}

func (t *pendingInitializeTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	err := t.runPendingInitialize(ctx, st, runner)
	if err != nil && st.Op != nil && st.Op.GetRepoGuid() != "" {
		return NotifyError(ctx, runner, t.Name(), err)
	}
	return err
}

func (t *pendingInitializeTask) runPendingInitialize(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	backoff := exponentialBackoff(t.initialBackoff, t.maxBackoff)
	retryOrCancel := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &TaskRetryError{
			Err:     err,
			Backoff: backoff,
		}
	}

	repoCfg := t.Repo()
	if repoCfg == nil {
		return errors.New("initialize task has nil repo")
	}

	rorch, err := runner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return retryOrCancel(fmt.Errorf("couldn't get repo %q: %w", t.RepoID(), err))
	}

	attemptCtx, cancel := context.WithTimeout(ctx, initializeTimeout)
	defer cancel()

	var discoveredExisting bool
	existsErr := rorch.Exists(attemptCtx)
	switch {
	case existsErr == nil:
		discoveredExisting = true
	case errors.Is(existsErr, restic.ErrRepoNotFound):
		if !t.allowInit {
			return retryOrCancel(fmt.Errorf("repository not found at %q (auto-initialize disabled)", repoCfg.GetUri()))
		}
		if st.Op != nil {
			opInit := ensureOperationInitialize(st.Op)
			if err := runWithOutputLogref(runner, st.Op, func(id string) {
				opInit.OutputLogref = id
			}, func(writer io.Writer) error {
				if err := rorch.Init(attemptCtx, writer); err != nil {
					return fmt.Errorf("initialize repo %q: %w", t.RepoID(), err)
				}
				return nil
			}); err != nil {
				return retryOrCancel(err)
			}
		} else if err := rorch.Init(attemptCtx, io.Discard); err != nil {
			return retryOrCancel(fmt.Errorf("initialize repo %q: %w", t.RepoID(), err))
		}
	default:
		// Never run restic init on non-ErrRepoNotFound probe errors (offline NAS,
		// wrong password, SFTP timeout, S3 403, untrusted host key).
		return retryOrCancel(existsErr)
	}

	guid, err := rorch.RepoGUID()
	if err != nil {
		return retryOrCancel(fmt.Errorf("get repo %q guid: %w", t.RepoID(), err))
	}
	if guid == "" {
		return retryOrCancel(fmt.Errorf("get repo %q guid: empty guid", t.RepoID()))
	}

	var prevGUID, prevMsg string
	if st.Op != nil {
		prevGUID = st.Op.RepoGuid
		prevMsg = st.Op.DisplayMessage
		st.Op.RepoGuid = guid
		if discoveredExisting {
			st.Op.DisplayMessage = "Connected to existing repository"
		} else {
			st.Op.DisplayMessage = ""
		}
		if err := runner.UpdateOperation(st.Op); err != nil {
			st.Op.RepoGuid = prevGUID
			st.Op.DisplayMessage = prevMsg
			return retryOrCancel(fmt.Errorf("update operation: %w", err))
		}
	}

	if t.onResolved != nil {
		if err := t.onResolved(ctx, repoCfg.GetId(), repoCfg.GetUri(), guid); err != nil {
			if st.Op != nil {
				st.Op.RepoGuid = prevGUID
				st.Op.DisplayMessage = prevMsg
				_ = runner.UpdateOperation(st.Op)
			}
			if errors.Is(err, TaskCancelledError{}) {
				return err
			}
			return retryOrCancel(err)
		}
	}

	return nil
}
