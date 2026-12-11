package health

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/stretchr/testify/assert"
)

type stubOpStore struct {
	oplog.OpStore
	queryFn func(oplog.Query, func(*v1.Operation) error) error
}

func (s *stubOpStore) Query(q oplog.Query, f func(*v1.Operation) error) error {
	if s.queryFn != nil {
		return s.queryFn(q, f)
	}
	return s.OpStore.Query(q, f)
}

func TestLivenessHandler(t *testing.T) {
	req, err := http.NewRequest("GET", "/healthz", nil)
	assert.NoError(t, err)

	rr := httptest.NewRecorder()
	handler := http.HandlerFunc(LivenessHandler)

	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code, "Expected 200 OK for Liveness")
	assert.Equal(t, "OK\n", rr.Body.String(), "Expected 'OK' body")
}

func TestReadyHandler(t *testing.T) {
	t.Run("Happy - App is ready", func(t *testing.T) {
		store := memstore.NewMemStore()
		store.Add(&v1.Operation{}) // seed with at least one op
		o, err := oplog.NewOpLog(store)
		assert.NoError(t, err)

		req, err := http.NewRequest("GET", "/readyz", nil)
		assert.NoError(t, err)

		rr := httptest.NewRecorder()
		handler := ReadyHandler(o)
		handler.ServeHTTP(rr, req)

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), `"READY"`)
	})

	t.Run("Happy - Empty store is ready", func(t *testing.T) {
		store := memstore.NewMemStore()
		o, err := oplog.NewOpLog(store)
		assert.NoError(t, err)

		req, err := http.NewRequest("GET", "/readyz", nil)
		assert.NoError(t, err)

		rr := httptest.NewRecorder()
		handler := ReadyHandler(o)
		handler.ServeHTTP(rr, req)

		// Empty store is still a healthy, queryable store → READY
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), `"READY"`)
	})

	t.Run("Sad - Operation log query fails", func(t *testing.T) {
		store := &stubOpStore{
			OpStore: memstore.NewMemStore(),
			queryFn: func(oplog.Query, func(*v1.Operation) error) error {
				return errors.New("sqlite error at /secret/path")
			},
		}
		o, err := oplog.NewOpLog(store)
		assert.NoError(t, err)

		req, err := http.NewRequest("GET", "/readyz", nil)
		assert.NoError(t, err)

		rr := httptest.NewRecorder()
		handler := ReadyHandler(o)
		handler.ServeHTTP(rr, req)

		assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
		assert.Contains(t, rr.Body.String(), `"DOWN"`)
		assert.Contains(t, rr.Body.String(), `"operation log unavailable"`)
		assert.NotContains(t, rr.Body.String(), "/secret/path")
	})

	t.Run("Sad - Operation log query times out and single-flights concurrent probes", func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		finished := make(chan struct{})
		closeRelease := sync.OnceFunc(func() { close(release) })
		t.Cleanup(closeRelease)

		store := &stubOpStore{
			OpStore: memstore.NewMemStore(),
			queryFn: func(oplog.Query, func(*v1.Operation) error) error {
				if calls.Add(1) == 1 {
					<-release
					close(finished)
				}
				return nil
			},
		}
		o, err := oplog.NewOpLog(store)
		assert.NoError(t, err)

		handler := readyHandler(o, 40*time.Millisecond)

		var wg sync.WaitGroup
		recorders := make([]*httptest.ResponseRecorder, 2)
		for i := range recorders {
			recorders[i] = httptest.NewRecorder()
			wg.Add(1)
			go func(rr *httptest.ResponseRecorder) {
				defer wg.Done()
				req, err := http.NewRequest("GET", "/readyz", nil)
				assert.NoError(t, err)
				handler.ServeHTTP(rr, req)
			}(recorders[i])
		}
		wg.Wait()

		for _, rr := range recorders {
			assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
			assert.Contains(t, rr.Body.String(), `"DOWN"`)
			assert.Contains(t, rr.Body.String(), `"operation log query timed out"`)
		}
		assert.Equal(t, int32(1), calls.Load())

		closeRelease()
		<-finished

		req, err := http.NewRequest("GET", "/readyz", nil)
		assert.NoError(t, err)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), `"READY"`)
	})
}
