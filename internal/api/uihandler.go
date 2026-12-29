package api

import (
	"context"
	"errors"
	"os"
	"time"

	"connectrpc.com/connect"
	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1/v1connect"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/protoutil"
)

const (
	defaultPreviewScheduleCount = 3
	maxPreviewScheduleCount     = 20
)

type BackrestUIHandler struct {
	v1connect.UnimplementedBackrestUIHandler
	config config.ConfigStore
	oplog  *oplog.OpLog
}

var _ v1connect.BackrestUIHandler = &BackrestUIHandler{}

func NewBackrestUIHandler(config config.ConfigStore, oplog *oplog.OpLog) *BackrestUIHandler {
	return &BackrestUIHandler{
		config: config,
		oplog:  oplog,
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
