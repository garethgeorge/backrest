package health

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/oplog"
	"go.uber.org/zap"
)

// LivenessHandler responds 200 OK.
func LivenessHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("OK\n"))
}

type ReadyResponse struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

func writeReady(w http.ResponseWriter, status, reason string) {
	code := http.StatusOK
	if status != "READY" {
		code = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(ReadyResponse{Status: status, Reason: reason})
}

type readyProbe struct {
	done chan struct{}
	err  error
}

// ReadyHandler returns a handler for /readyz. It checks that the
// operation log is queryable by running a simple query.
func ReadyHandler(opLog *oplog.OpLog) http.HandlerFunc {
	return readyHandler(opLog, env.ReadyTimeout())
}

func readyHandler(opLog *oplog.OpLog, readyTimeout time.Duration) http.HandlerFunc {
	var mu sync.Mutex
	var inFlight *readyProbe

	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		probe := inFlight
		if probe == nil {
			probe = &readyProbe{done: make(chan struct{})}
			inFlight = probe
			go func(p *readyProbe) {
				q := oplog.Query{}.SetReversed(true).SetLimit(1)
				p.err = opLog.Query(q, func(op *v1.Operation) error {
					return nil
				})
				mu.Lock()
				if inFlight == p {
					inFlight = nil
				}
				mu.Unlock()
				close(p.done)
			}(probe)
		}
		mu.Unlock()

		timer := time.NewTimer(readyTimeout)
		defer timer.Stop()

		select {
		case <-probe.done:
			if probe.err != nil {
				zap.L().Error("readyz: operation log query failed", zap.Error(probe.err))
				writeReady(w, "DOWN", "operation log unavailable")
				return
			}
			writeReady(w, "READY", "")
		case <-timer.C:
			writeReady(w, "DOWN", "operation log query timed out")
		case <-r.Context().Done():
		}
	}
}
