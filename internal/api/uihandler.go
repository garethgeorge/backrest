package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"connectrpc.com/connect"
	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1/v1connect"
	"github.com/garethgeorge/backrest/internal/config"
	hooktypes "github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	defaultPreviewScheduleCount = 3
	maxPreviewScheduleCount     = 20
)

type BackrestUIHandler struct {
	v1connect.UnimplementedBackrestUIHandler
	config         config.ConfigStore
	orchestrator   *orchestrator.Orchestrator
	oplog          *oplog.OpLog
	dockerProvider DockerProvider
}

var _ v1connect.BackrestUIHandler = &BackrestUIHandler{}

func NewBackrestUIHandler(config config.ConfigStore, orchestrator *orchestrator.Orchestrator, oplog *oplog.OpLog, dockerProvider DockerProvider) *BackrestUIHandler {
	return &BackrestUIHandler{
		config:         config,
		orchestrator:   orchestrator,
		oplog:          oplog,
		dockerProvider: dockerProvider,
	}
}

func (s *BackrestUIHandler) PathAutocomplete(ctx context.Context, path *connect.Request[types.StringValue]) (*connect.Response[types.StringList], error) {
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

func (s *BackrestUIHandler) PreviewSchedule(ctx context.Context, req *connect.Request[v1.PreviewScheduleRequest]) (*connect.Response[v1.PreviewScheduleResponse], error) {
	sched := req.Msg.GetSchedule()
	if sched == nil || sched.GetSchedule() == nil {
		return connect.NewResponse(&v1.PreviewScheduleResponse{
			Valid: false,
			Error: "schedule is required",
		}), nil
	}

	if err := protoutil.ValidateSchedule(sched); err != nil {
		return connect.NewResponse(&v1.PreviewScheduleResponse{
			Valid: false,
			Error: err.Error(),
		}), nil
	}

	if _, disabled := sched.GetSchedule().(*v1.Schedule_Disabled); disabled {
		return connect.NewResponse(&v1.PreviewScheduleResponse{
			Valid: true,
		}), nil
	}

	count := int(req.Msg.GetCount())
	if count <= 0 {
		count = defaultPreviewScheduleCount
	} else if count > maxPreviewScheduleCount {
		count = maxPreviewScheduleCount
	}

	cur := time.Now()
	times := make([]int64, 0, count)
	for i := 0; i < count; i++ {
		next, err := protoutil.ResolveSchedule(sched, cur, cur)
		if err != nil || next.IsZero() || !next.After(cur) {
			if i == 0 {
				var errMsg string
				switch {
				case err != nil:
					errMsg = err.Error()
				case next.IsZero():
					errMsg = "expression never matches a real date"
				default:
					errMsg = "schedule does not produce a future run time"
				}
				return connect.NewResponse(&v1.PreviewScheduleResponse{
					Valid: false,
					Error: errMsg,
				}), nil
			}
			break
		}
		times = append(times, next.UnixMilli())
		cur = next
	}

	return connect.NewResponse(&v1.PreviewScheduleResponse{
		Valid:          true,
		NextRunTimesMs: times,
	}), nil
}

// GetCapabilities implements v1.BackrestUI.GetCapabilities.
func (s *BackrestUIHandler) GetCapabilities(ctx context.Context, req *connect.Request[emptypb.Empty]) (*connect.Response[v1.CapabilitiesResponse], error) {
	var resp *v1.CapabilitiesResponse
	if s.orchestrator != nil {
		resp = s.orchestrator.Capabilities()
	} else {
		resp = repo.NewEngineRegistry().Capabilities()
		resp.HookTypes = hooktypes.DefaultRegistry().Descriptors()
	}
	resp.ConfigReadOnly = config.IsReadOnly(s.config)
	return connect.NewResponse(resp), nil
}

// GetDownloadURL returns a signed download URL given an operation ID and file path.
func (s *BackrestUIHandler) GetDownloadURL(ctx context.Context, req *connect.Request[v1.GetDownloadURLRequest]) (*connect.Response[types.StringValue], error) {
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

// ListDockerContainers returns discovered Docker containers, their mounts, and daemon availability.
func (s *BackrestUIHandler) ListDockerContainers(ctx context.Context, req *connect.Request[v1.ListDockerContainersRequest]) (*connect.Response[v1.ListDockerContainersResponse], error) {
	if s.dockerProvider == nil {
		return connect.NewResponse(&v1.ListDockerContainersResponse{
			Available: false,
		}), nil
	}
	return connect.NewResponse(s.dockerProvider.ListContainers(ctx, req.Msg.GetForceRefresh())), nil
}
