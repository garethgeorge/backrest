package syncapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/gen/go/v1sync/v1syncconnect"
	"github.com/garethgeorge/backrest/internal/api/syncapi/permissions"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/security"
	"github.com/garethgeorge/backrest/internal/testutil"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/protobuf/proto"
)

func waitForPeerStateMatch(
	t *testing.T,
	ctx context.Context,
	peer *peerUnderTest,
	keyID string,
	desc string,
	pred func(*PeerState) bool,
) *PeerState {
	t.Helper()
	ctx, cancel := testutil.WithDeadlineFromTest(t, ctx)
	defer cancel()

	ch := peer.manager.peerStateManager.OnStateChanged().SubscribeWithCapacity(64)
	defer peer.manager.peerStateManager.OnStateChanged().Unsubscribe(ch)

	if st := peer.manager.peerStateManager.GetPeerState(keyID); st != nil && pred(st) {
		return st
	}

	var last *PeerState
	for {
		select {
		case st, ok := <-ch:
			if !ok {
				t.Fatalf("state channel closed while waiting for %s (last=%+v)", desc, last)
			}
			if st.KeyID != keyID {
				continue
			}
			last = st
			if pred(st) {
				return st
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s (last=%+v, err=%v)", desc, last, ctx.Err())
		}
	}
}

func startH2CSyncServerOnly(t *testing.T, peer *peerUnderTest) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen h2c: %v", err)
	}
	addr := ln.Addr().String()

	mux := http.NewServeMux()
	syncHandler := NewBackrestSyncHandler(peer.manager)
	mux.Handle(v1syncconnect.NewBackrestSyncServiceHandler(syncHandler))

	server := &http.Server{
		Handler: h2c.NewHandler(mux, &http2.Server{}),
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-ctx.Done()
		_ = server.Shutdown(context.Background())
	}()
	go func() {
		defer wg.Done()
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("upstream h2c server failed: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	return addr
}

func testTLSConfigForServer(t *testing.T, srv *httptest.Server) *tls.Config {
	t.Helper()
	cert := srv.Certificate()
	if cert == nil {
		t.Fatal("httptest server has nil certificate")
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{
		RootCAs: pool,
	}
}

func TestNewSyncHTTPClient_URLValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{name: "http", url: "http://127.0.0.1:9898"},
		{name: "https", url: "https://backrest.example.com"},
		{name: "https with trailing slash and spaces", url: "  https://backrest.example.com:9898/  "},
		{name: "uppercase scheme", url: "HTTPS://backrest.example.com:443"},
		{name: "missing host", url: "https://", wantErr: true},
		{name: "unsupported scheme", url: "ftp://backrest.example.com", wantErr: true},
		{name: "missing scheme", url: "backrest.example.com:9898", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := newSyncHTTPClient(tc.url, syncTransportOptions{})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for URL %q, got nil", tc.url)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for URL %q: %v", tc.url, err)
			}
			if c == nil {
				t.Fatal("expected non-nil http.Client")
			}
		})
	}
}

func TestSyncOverHTTPSReverseProxyToH2C(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	pairingSecret, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		t.Fatal(err)
	}

	hostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "tls-host",
		Repos: []*v1.Repo{
			{Id: defaultRepoID, Guid: repoGUID, Uri: "local:///tmp/host"},
		},
		Multihost: &v1.Multihost{
			Identity: hostKey,
			PairingTokens: []*v1.Multihost_PairingToken{
				{
					Secret:        pairingSecret,
					Label:         "tls-proxy-token",
					CreatedAtUnix: time.Now().Unix(),
					ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
					MaxUses:       1,
				},
			},
		},
	}

	peerHost := newPeerUnderTest(t, hostConfig)
	upstreamAddr := startH2CSyncServerOnly(t, peerHost)
	upstreamURL, err := url.Parse("http://" + upstreamAddr)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate Traefik/Caddy TLS termination (h2 over TLS) forwarding to Backrest's
	// h2c listener, routing only /v1sync.BackrestSyncService/* and returning 404 elsewhere.
	rp := httputil.NewSingleHostReverseProxy(upstreamURL)
	rp.FlushInterval = -1
	rp.Transport = &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}

	proxyMux := http.NewServeMux()
	proxyMux.HandleFunc("/v1sync.BackrestSyncService/", func(w http.ResponseWriter, r *http.Request) {
		rp.ServeHTTP(w, r)
	})
	proxyMux.HandleFunc("/", http.NotFound)

	proxyServer := httptest.NewUnstartedServer(proxyMux)
	proxyServer.EnableHTTP2 = true
	proxyServer.StartTLS()
	defer proxyServer.Close()

	// Include whitespace and trailing slash to verify URL normalization works behind proxies.
	instanceURL := "  " + proxyServer.URL + "/  "

	clientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "tls-client",
		Repos: []*v1.Repo{
			{Id: defaultRepoID, Guid: repoGUID, Uri: "local:///tmp/client"},
		},
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:                hostKey.Keyid,
					InstanceId:           "tls-host",
					InstanceUrl:          instanceURL,
					InitialPairingSecret: pairingSecret,
					Permissions: []*v1.Multihost_Permission{
						{
							Type:   v1.Multihost_Permission_PERMISSION_READ_OPERATIONS,
							Scopes: []string{"*"},
						},
					},
				},
			},
		},
	}

	peerClient := newPeerUnderTest(t, clientConfig)
	peerClient.manager.syncTLSConfig = testTLSConfigForServer(t, proxyServer)

	if err := peerClient.oplog.Add(testutil.OperationsWithDefaults(&v1.Operation{
		InstanceId:      "tls-client",
		RepoId:          defaultRepoID,
		RepoGuid:        repoGUID,
		PlanId:          defaultPlanID,
		UnixTimeStartMs: time.Now().UnixMilli() - 1000,
		UnixTimeEndMs:   time.Now().UnixMilli(),
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		Op:              &v1.Operation_OperationBackup{},
	}, []*v1.Operation{
		{DisplayMessage: "synced-over-https-proxy"},
	})...); err != nil {
		t.Fatalf("add client op: %v", err)
	}

	syncCtx, cancelSync := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); peerHost.manager.RunSync(syncCtx) }()
	go func() { defer wg.Done(); peerClient.manager.RunSync(syncCtx) }()
	defer func() {
		cancelSync()
		wg.Wait()
	}()

	tryConnect(t, ctx, peerClient, clientConfig.Multihost.KnownHosts[0])

	// Pairing token should be consumed and operation should sync through the TLS->h2c proxy.
	testutil.Try(t, ctx, func() error {
		cfg, err := peerHost.configMgr.Get()
		if err != nil {
			return err
		}
		if len(cfg.GetMultihost().GetAuthorizedClients()) != 1 {
			return fmt.Errorf("expected 1 authorized client, got %d", len(cfg.GetMultihost().GetAuthorizedClients()))
		}
		if len(cfg.GetMultihost().GetPairingTokens()) != 0 {
			return fmt.Errorf("expected pairing token to be consumed, got %d remaining", len(cfg.GetMultihost().GetPairingTokens()))
		}
		return nil
	})

	tryExpectOperationsSynced(t, ctx, peerHost, peerClient, oplog.Query{}.SetInstanceID("tls-client").SetRepoGUID(repoGUID), "operation should sync through HTTPS TLS reverse proxy")
}

func TestSyncClient_HTTP404SurfacesErrorInsteadOfEOF(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	// TLS HTTP/2 server that returns 404 for all paths (simulating misconfigured Traefik router).
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	clientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "client-404",
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       hostKey.Keyid,
					InstanceId:  "host-404",
					InstanceUrl: srv.URL,
				},
			},
		},
	}

	peerClient := newPeerUnderTest(t, clientConfig)
	peerClient.manager.syncTLSConfig = testTLSConfigForServer(t, srv)
	peerClient.manager.syncClientRetryDelay = 100 * time.Millisecond

	syncCtx, cancelSync := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); peerClient.manager.RunSync(syncCtx) }()
	defer func() {
		cancelSync()
		wg.Wait()
	}()

	st := waitForPeerStateMatch(t, ctx, peerClient, hostKey.Keyid, "404 status message", func(ps *PeerState) bool {
		return ps.ConnectionState == v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED &&
			strings.Contains(ps.ConnectionStateMessage, "404")
	})
	if strings.Contains(st.ConnectionStateMessage, "write envelope: EOF") {
		t.Fatalf("expected 404 error to be surfaced rather than masked as write envelope: EOF, got %q", st.ConnectionStateMessage)
	}
}

func TestSyncClient_TLSWithoutH2ALPNFailsCleanly(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	// Default httptest.NewTLSServer has EnableHTTP2=false (negotiates http/1.1 or no h2 ALPN).
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()

	clientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "client-no-h2",
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       hostKey.Keyid,
					InstanceId:  "host-no-h2",
					InstanceUrl: srv.URL,
				},
			},
		},
	}

	peerClient := newPeerUnderTest(t, clientConfig)
	peerClient.manager.syncTLSConfig = testTLSConfigForServer(t, srv)
	peerClient.manager.syncClientRetryDelay = 100 * time.Millisecond

	syncCtx, cancelSync := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); peerClient.manager.RunSync(syncCtx) }()
	defer func() {
		cancelSync()
		wg.Wait()
	}()

	st := waitForPeerStateMatch(t, ctx, peerClient, hostKey.Keyid, "ALPN error message", func(ps *PeerState) bool {
		return ps.ConnectionState == v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED &&
			(strings.Contains(ps.ConnectionStateMessage, "ALPN") || strings.Contains(ps.ConnectionStateMessage, "no application protocol"))
	})
	if strings.Contains(st.ConnectionStateMessage, "write envelope: EOF") {
		t.Fatalf("expected TLS/ALPN error message instead of write envelope: EOF, got %q", st.ConnectionStateMessage)
	}
}

func TestSyncClient_DialErrorSurfacesRealCause(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	// Unused port -> immediate connection refused.
	closedAddr := testutil.AllocOpenBindAddr(t)

	clientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "client-refused",
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       hostKey.Keyid,
					InstanceId:  "host-refused",
					InstanceUrl: fmt.Sprintf("http://%s", closedAddr),
				},
			},
		},
	}

	peerClient := newPeerUnderTest(t, clientConfig)
	peerClient.manager.syncDialTimeout = 200 * time.Millisecond
	peerClient.manager.syncHandshakeTimeout = 500 * time.Millisecond
	peerClient.manager.syncClientRetryDelay = 100 * time.Millisecond

	syncCtx, cancelSync := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); peerClient.manager.RunSync(syncCtx) }()
	defer func() {
		cancelSync()
		wg.Wait()
	}()

	st := waitForPeerStateMatch(t, ctx, peerClient, hostKey.Keyid, "connection refused message", func(ps *PeerState) bool {
		return ps.ConnectionState == v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED &&
			ps.ConnectionStateMessage != "" &&
			ps.ConnectionStateMessage != "disconnected"
	})
	if strings.Contains(st.ConnectionStateMessage, "write envelope: EOF") {
		t.Fatalf("expected underlying dial error instead of write envelope: EOF, got %q", st.ConnectionStateMessage)
	}
}

func TestSyncClient_StalledHandshakesTimeoutAndRetry(t *testing.T) {
	runSilentTCPStallTest := func(t *testing.T, scheme string, dialTimeout, tlsTimeout, handshakeTimeout time.Duration, wantMsgSubstr string) {
		t.Helper()
		core, logs := observer.New(zap.InfoLevel)
		restoreLogger := zap.ReplaceGlobals(zap.New(core))
		defer restoreLogger()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()

		var acceptedCount atomic.Int32
		var connsMu sync.Mutex
		var acceptedConns []net.Conn
		defer func() {
			connsMu.Lock()
			for _, c := range acceptedConns {
				_ = c.Close()
			}
			connsMu.Unlock()
		}()

		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				acceptedCount.Add(1)
				connsMu.Lock()
				acceptedConns = append(acceptedConns, conn)
				connsMu.Unlock()
				// Intentionally hold connection open without sending TLS ServerHello,
				// HTTP/2 SETTINGS, or KEM responses.
			}
		}()

		hostKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		clientKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}

		clientConfig := &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "stalled-client",
			Multihost: &v1.Multihost{
				Identity: clientKey,
				KnownHosts: []*v1.Multihost_Peer{
					{
						Keyid:       hostKey.Keyid,
						InstanceId:  "stalled-host",
						InstanceUrl: fmt.Sprintf("%s://%s", scheme, ln.Addr().String()),
					},
				},
			},
		}

		peerClient := newPeerUnderTest(t, clientConfig)
		peerClient.manager.syncDialTimeout = dialTimeout
		peerClient.manager.syncTLSHandshakeTimeout = tlsTimeout
		peerClient.manager.syncHandshakeTimeout = handshakeTimeout
		peerClient.manager.syncClientRetryDelay = 100 * time.Millisecond

		syncCtx, cancelSync := context.WithCancel(ctx)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); peerClient.manager.RunSync(syncCtx) }()
		defer func() {
			cancelSync()
			wg.Wait()
		}()

		st := waitForPeerStateMatch(t, ctx, peerClient, hostKey.Keyid, "stalled handshake timeout state", func(ps *PeerState) bool {
			return ps.ConnectionState == v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED &&
				strings.Contains(ps.ConnectionStateMessage, wantMsgSubstr)
		})
		t.Logf("observed stalled peer state message: %q", st.ConnectionStateMessage)

		// Verify the client retries and creates a new connection after timing out.
		testutil.Try(t, ctx, func() error {
			if got := acceptedCount.Load(); got < 2 {
				return fmt.Errorf("expected client to retry and dial >= 2 times, got %d", got)
			}
			return nil
		})

		// Verify the failure and retry were logged clearly.
		var sawLostLog, sawRetryLog bool
		for _, entry := range logs.All() {
			if strings.Contains(entry.Message, "lost stream connection to peer") {
				sawLostLog = true
			}
			if strings.Contains(entry.Message, "disconnected, will retry after") {
				sawRetryLog = true
			}
		}
		if !sawLostLog || !sawRetryLog {
			t.Fatalf("expected both lost-connection and retry logs, got lost=%v retry=%v", sawLostLog, sawRetryLog)
		}
	}

	t.Run("http accepted TCP conn stalling before HTTP2 SETTINGS or KEM", func(t *testing.T) {
		runSilentTCPStallTest(t, "http", 200*time.Millisecond, 200*time.Millisecond, 200*time.Millisecond, "sync handshake timed out")
	})

	t.Run("https stalled TLS handshake", func(t *testing.T) {
		runSilentTCPStallTest(t, "https", 200*time.Millisecond, 150*time.Millisecond, 1*time.Second, "TLS handshake")
	})

	t.Run("http server sends HTTP 200 headers then stalls before KEM encapsulation", func(t *testing.T) {
		testutil.InstallZapLogger(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		var reqCount atomic.Int32
		var serverCtxCancelled atomic.Int32

		mux := http.NewServeMux()
		mux.HandleFunc(v1syncconnect.BackrestSyncServiceSyncProcedure, func(w http.ResponseWriter, r *http.Request) {
			reqCount.Add(1)
			w.Header().Set("Content-Type", "application/connect+proto")
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-r.Context().Done()
			serverCtxCancelled.Add(1)
		})

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		addr := ln.Addr().String()
		srv := &http.Server{
			Handler: h2c.NewHandler(mux, &http2.Server{}),
		}
		go func() { _ = srv.Serve(ln) }()
		defer srv.Shutdown(context.Background())

		hostKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		clientKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}

		clientConfig := &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "stalled-kem-client",
			Multihost: &v1.Multihost{
				Identity: clientKey,
				KnownHosts: []*v1.Multihost_Peer{
					{
						Keyid:       hostKey.Keyid,
						InstanceId:  "stalled-kem-host",
						InstanceUrl: fmt.Sprintf("http://%s", addr),
					},
				},
			},
		}

		peerClient := newPeerUnderTest(t, clientConfig)
		peerClient.manager.syncDialTimeout = 200 * time.Millisecond
		peerClient.manager.syncHandshakeTimeout = 200 * time.Millisecond
		peerClient.manager.syncClientRetryDelay = 100 * time.Millisecond

		syncCtx, cancelSync := context.WithCancel(ctx)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); peerClient.manager.RunSync(syncCtx) }()
		defer func() {
			cancelSync()
			wg.Wait()
		}()

		waitForPeerStateMatch(t, ctx, peerClient, hostKey.Keyid, "KEM handshake timeout", func(ps *PeerState) bool {
			return ps.ConnectionState == v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED &&
				strings.Contains(ps.ConnectionStateMessage, "sync handshake timed out")
		})

		testutil.Try(t, ctx, func() error {
			if reqCount.Load() < 2 {
				return fmt.Errorf("expected >= 2 sync attempts, got %d", reqCount.Load())
			}
			if serverCtxCancelled.Load() < 1 {
				return fmt.Errorf("expected server request context to cancel cleanly on client timeout, got %d", serverCtxCancelled.Load())
			}
			return nil
		})
	})
}

func TestSyncClient_HealthyIdleStreamNotInterruptedByHandshakeDeadline(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)

	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerClientAddr := testutil.AllocOpenBindAddr(t)

	peerHostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos: []*v1.Repo{
			{Id: defaultRepoID, Guid: repoGUID, Uri: "test-uri"},
		},
		Multihost: &v1.Multihost{
			Identity: hostKey,
			AuthorizedClients: []*v1.Multihost_Peer{
				{Keyid: clientKey.Keyid, InstanceId: defaultClientID},
			},
		},
	}

	peerClientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Repos: []*v1.Repo{
			{Id: defaultRepoID, Guid: repoGUID, Uri: "local:///tmp/client"},
		},
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       hostKey.Keyid,
					InstanceId:  defaultHostID,
					InstanceUrl: fmt.Sprintf("http://%s", peerHostAddr),
					Permissions: []*v1.Multihost_Permission{
						{
							Type:   v1.Multihost_Permission_PERMISSION_READ_OPERATIONS,
							Scopes: []string{"*"},
						},
					},
				},
			},
		},
	}

	peerHost := newPeerUnderTest(t, peerHostConfig)
	peerClient := newPeerUnderTest(t, peerClientConfig)

	// Intentionally configure a very short handshake timeout (150ms) and verify
	// that a connected idle stream stays CONNECTED well past 150ms.
	peerClient.manager.syncHandshakeTimeout = 150 * time.Millisecond

	startRunningSyncAPI(t, peerHost, peerHostAddr)
	startRunningSyncAPI(t, peerClient, peerClientAddr)

	tryConnect(t, ctx, peerClient, peerClientConfig.Multihost.KnownHosts[0])

	stateEvents := peerClient.manager.peerStateManager.OnStateChanged().SubscribeWithCapacity(64)
	defer peerClient.manager.peerStateManager.OnStateChanged().Unsubscribe(stateEvents)

	idleWait := time.NewTimer(450 * time.Millisecond)
	defer idleWait.Stop()
	for done := false; !done; {
		select {
		case ev := <-stateEvents:
			if ev.KeyID == hostKey.Keyid && ev.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
				t.Fatalf("healthy idle stream was unexpectedly interrupted: state=%v msg=%q", ev.ConnectionState, ev.ConnectionStateMessage)
			}
		case <-idleWait.C:
			done = true
		}
	}

	// Verify the stream is still healthy and forwards new operations after the idle window.
	if err := peerClient.oplog.Add(testutil.OperationsWithDefaults(&v1.Operation{
		InstanceId:      defaultClientID,
		RepoId:          defaultRepoID,
		RepoGuid:        repoGUID,
		PlanId:          defaultPlanID,
		UnixTimeStartMs: time.Now().UnixMilli() - 1000,
		UnixTimeEndMs:   time.Now().UnixMilli(),
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		Op:              &v1.Operation_OperationBackup{},
	}, []*v1.Operation{
		{DisplayMessage: "post-idle-op"},
	})...); err != nil {
		t.Fatalf("add op after idle wait: %v", err)
	}

	tryExpectOperationsSynced(t, ctx, peerHost, peerClient, oplog.Query{}.SetInstanceID(defaultClientID).SetRepoGUID(repoGUID), "operation should sync on long-lived stream past handshake timeout")
}

func TestSyncServer_PeerStateUpdatesOnClientDisconnect(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerHost := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Multihost: &v1.Multihost{
			Identity: hostKey,
			AuthorizedClients: []*v1.Multihost_Peer{
				{Keyid: clientKey.Keyid, InstanceId: defaultClientID},
			},
		},
	})
	startRunningSyncAPI(t, peerHost, peerHostAddr)

	clientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       hostKey.Keyid,
					InstanceId:  defaultHostID,
					InstanceUrl: fmt.Sprintf("http://%s", peerHostAddr),
				},
			},
		},
	}
	peerClient := newPeerUnderTest(t, clientConfig)

	clientCtx, cancelClient := context.WithCancel(ctx)
	var clientWg sync.WaitGroup
	clientWg.Add(1)
	go func() {
		defer clientWg.Done()
		peerClient.manager.RunSync(clientCtx)
	}()

	tryConnect(t, ctx, peerClient, clientConfig.Multihost.KnownHosts[0])
	waitForPeerStateMatch(t, ctx, peerHost, clientKey.Keyid, "server observes client CONNECTED", func(ps *PeerState) bool {
		return ps.ConnectionState == v1sync.ConnectionState_CONNECTION_STATE_CONNECTED
	})

	// Stop the client and verify the server updates its PeerState to DISCONNECTED.
	cancelClient()
	clientWg.Wait()

	waitForPeerStateMatch(t, ctx, peerHost, clientKey.Keyid, "server observes client DISCONNECTED", func(ps *PeerState) bool {
		return ps.ConnectionState == v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED
	})
}

func TestSyncManager_InvalidInstanceURLSurfacesPeerStateError(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	peerClient := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       hostKey.Keyid,
					InstanceId:  "bad-url-host",
					InstanceUrl: "ftp://invalid.example.com",
				},
			},
		},
	})

	syncCtx, cancelSync := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		peerClient.manager.RunSync(syncCtx)
	}()
	defer func() {
		cancelSync()
		wg.Wait()
	}()

	st := waitForPeerStateMatch(t, ctx, peerClient, hostKey.Keyid, "invalid scheme error in PeerState", func(ps *PeerState) bool {
		return ps.ConnectionState == v1sync.ConnectionState_CONNECTION_STATE_ERROR_INTERNAL &&
			strings.Contains(ps.ConnectionStateMessage, "unsupported instance URL scheme")
	})
	if st == nil {
		t.Fatal("expected non-nil PeerState")
	}
}

func TestSyncServer_RapidDisplacementPeerStateRemainsConnected(t *testing.T) {
	t.Run("atomic connect and stale disconnect interleaving", func(t *testing.T) {
		testutil.InstallZapLogger(t)

		psm := NewInMemoryPeerStateManager()
		mgr := &SyncManager{
			connectedPeers:   make(map[string]*connectedPeerHandle),
			serverPeerSeq:    make(map[string]uint64),
			peerStateManager: psm,
		}

		const peerKey = "ed25519.stress-peer"
		const iterations = 150

		var wg sync.WaitGroup
		var finalHandle *connectedPeerHandle

		for i := 0; i < iterations; i++ {
			h := &connectedPeerHandle{stream: newBidiSyncCommandStream()}
			st := newPeerState("stress-client", peerKey)
			st.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_CONNECTED
			st.ConnectionStateMessage = "connected"
			st.LastHeartbeat = time.Now()

			prev := mgr.connectServerPeer(peerKey, h, st)
			if i == iterations-1 {
				finalHandle = h
			}

			// Simulate displaced session exiting concurrently (possibly after newer
			// sessions have also connected/disconnected).
			if prev != nil {
				wg.Add(1)
				go func(displaced *connectedPeerHandle) {
					defer wg.Done()
					_ = mgr.updateServerPeerState(peerKey, displaced, func(ps *PeerState) {
						ps.LastHeartbeat = time.Now()
					})
					mgr.unregisterConnectedPeer(peerKey, displaced)
					mgr.disconnectServerPeer(peerKey, displaced, func() *PeerState {
						s := newPeerState("stress-client", peerKey)
						s.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED
						s.ConnectionStateMessage = "stale displaced disconnect"
						return s
					})
				}(prev)
			}
		}

		wg.Wait()

		if got := mgr.GetConnectedPeer(peerKey); got != finalHandle {
			t.Fatalf("expected finalHandle to remain registered, got %v", got)
		}
		gotState := psm.GetPeerState(peerKey)
		if gotState == nil || gotState.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
			t.Fatalf("expected PeerState CONNECTED after rapid displacement, got %+v", gotState)
		}
	})

	t.Run("e2e rapid reconnects", func(t *testing.T) {
		testutil.InstallZapLogger(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		hostKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		clientKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}

		peerHost := newPeerUnderTest(t, &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: defaultHostID,
			Multihost: &v1.Multihost{
				Identity: hostKey,
				AuthorizedClients: []*v1.Multihost_Peer{
					{Keyid: clientKey.Keyid, InstanceId: defaultClientID},
				},
			},
		})
		hostAddr := startH2CSyncServerOnly(t, peerHost)

		hostSyncCtx, cancelHostSync := context.WithCancel(ctx)
		var hostWg sync.WaitGroup
		hostWg.Add(1)
		go func() {
			defer hostWg.Done()
			peerHost.manager.RunSync(hostSyncCtx)
		}()
		defer func() {
			cancelHostSync()
			hostWg.Wait()
		}()

		clientConfig := &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: defaultClientID,
			Multihost: &v1.Multihost{
				Identity: clientKey,
				KnownHosts: []*v1.Multihost_Peer{
					{
						Keyid:       hostKey.Keyid,
						InstanceId:  defaultHostID,
						InstanceUrl: fmt.Sprintf("http://%s", hostAddr),
					},
				},
			},
		}

		// Rapidly start overlapping client sessions with the same identity so each
		// displaces the previous live server session, then keep the last one alive.
		var prevCancel context.CancelFunc
		var prevWg *sync.WaitGroup
		var displacedWg sync.WaitGroup
		const rounds = 6
		for i := 0; i < rounds; i++ {
			c := newPeerUnderTest(t, clientConfig)
			cCtx, cCancel := context.WithCancel(ctx)
			cWg := new(sync.WaitGroup)
			cWg.Add(1)
			go func() {
				defer cWg.Done()
				c.manager.RunSync(cCtx)
			}()

			tryConnect(t, ctx, c, clientConfig.Multihost.KnownHosts[0])

			if prevCancel != nil {
				// Deliberately overlap briefly before cancelling the displaced client
				// so server-side displacement and teardown run concurrently.
				displacedWg.Add(1)
				go func(cancelFn context.CancelFunc, wg *sync.WaitGroup) {
					defer displacedWg.Done()
					cancelFn()
					wg.Wait()
				}(prevCancel, prevWg)
			}
			prevCancel = cCancel
			prevWg = cWg
		}
		defer func() {
			if prevCancel != nil {
				prevCancel()
				prevWg.Wait()
			}
			displacedWg.Wait()
		}()

		// Wait for all displaced clients to finish tearing down, then assert server
		// state reaches and remains CONNECTED with an active connectedPeer handle.
		displacedWg.Wait()
		testutil.Try(t, ctx, func() error {
			if peerHost.manager.GetConnectedPeer(clientKey.Keyid) == nil {
				return errors.New("waiting for active connectedPeer handle on server")
			}
			st := peerHost.manager.peerStateManager.GetPeerState(clientKey.Keyid)
			if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
				return fmt.Errorf("waiting for server PeerState CONNECTED, got %+v", st)
			}
			return nil
		})
		time.Sleep(100 * time.Millisecond)
		if peerHost.manager.GetConnectedPeer(clientKey.Keyid) == nil {
			t.Fatal("expected active connectedPeer handle on server after rapid displacement")
		}
		st := peerHost.manager.peerStateManager.GetPeerState(clientKey.Keyid)
		if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
			t.Fatalf("expected server PeerState CONNECTED after rapid displacement, got %+v", st)
		}
	})
}

type countingConfigStore struct {
	inner       config.ConfigStore
	updateCalls atomic.Int32
	updateErr   atomic.Pointer[error]
}

func (s *countingConfigStore) Get() (*v1.Config, error) {
	return s.inner.Get()
}

func (s *countingConfigStore) Update(cfg *v1.Config) error {
	if errPtr := s.updateErr.Load(); errPtr != nil && *errPtr != nil {
		return *errPtr
	}
	s.updateCalls.Add(1)
	return s.inner.Update(cfg)
}

func (s *countingConfigStore) Transform(fn func(cfg *v1.Config) (*v1.Config, error)) error {
	return s.inner.Transform(fn)
}

func TestSyncClient_ClearPairingSecretIdempotent(t *testing.T) {
	testutil.InstallZapLogger(t)

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	knownHost := &v1.Multihost_Peer{
		Keyid:                hostKey.Keyid,
		InstanceId:           defaultHostID,
		InstanceUrl:          "http://127.0.0.1:19898",
		InitialPairingSecret: "one-time-secret",
	}
	initialCfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Modno:    10,
		Instance: defaultClientID,
		Multihost: &v1.Multihost{
			Identity:   clientKey,
			KnownHosts: []*v1.Multihost_Peer{knownHost},
		},
	}

	store := &countingConfigStore{inner: &config.MemoryStore{Config: proto.Clone(initialCfg).(*v1.Config)}}
	cfgMgr := &config.ConfigManager{Store: store}
	mgr := &SyncManager{
		configMgr:        cfgMgr,
		peerStateManager: NewInMemoryPeerStateManager(),
	}

	snapshot := syncConfigSnapshot{
		config: proto.Clone(initialCfg).(*v1.Config),
	}
	client, err := NewSyncClient(mgr, snapshot, proto.Clone(knownHost).(*v1.Multihost_Peer), nil)
	if err != nil {
		t.Fatalf("NewSyncClient: %v", err)
	}

	newHandlerForSession := func() *syncSessionHandlerClient {
		return newSyncHandlerClient(
			client.l,
			mgr,
			client.syncConfigSnapshot,
			nil,
			client.peer,
			client.pairingSecret != "",
			nil,
		)
	}

	// 1. If Transform fails, pairingSecret remains set so a retry can clear it.
	saveErr := errors.New("disk full")
	store.updateErr.Store(&saveErr)
	h1 := newHandlerForSession()
	h1.OnPeerConfirmed()

	if h1.pairingSecretCleared {
		t.Fatalf("expected pairingSecretCleared to stay false after Transform failure")
	}
	if client.pairingSecret != "one-time-secret" {
		t.Fatalf("expected pairingSecret to stay set after Transform failure, got %q", client.pairingSecret)
	}
	if cfg, _ := cfgMgr.Get(); cfg.Modno != 10 {
		t.Fatalf("expected Modno to remain 10 after Transform failure, got %d", cfg.Modno)
	}

	// 2. Retry succeeds: clears InitialPairingSecret, bumps Modno once, flags pairingSecretCleared.
	var nilErr error
	store.updateErr.Store(&nilErr)
	h2 := newHandlerForSession()
	h2.OnPeerConfirmed()
	if !h2.pairingSecretCleared {
		t.Fatalf("expected pairingSecretCleared=true after successful OnPeerConfirmed")
	}
	client.pairingSecret = "" // mirrors SyncClient.RunSync clearing c.pairingSecret after wg.Wait()

	if got := store.updateCalls.Load(); got != 1 {
		t.Fatalf("expected 1 store.Update call, got %d", got)
	}
	cfg, err := cfgMgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Modno != 11 {
		t.Fatalf("expected Modno 11 after clearing pairing secret, got %d", cfg.Modno)
	}
	if cfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "" {
		t.Fatalf("expected InitialPairingSecret to be cleared in config")
	}

	// 3. Even if a handler with hasPairingSecret=true runs when config already has "",
	// Transform returns (nil, nil) without bumping Modno or writing config.
	h3 := newSyncHandlerClient(client.l, mgr, client.syncConfigSnapshot, nil, client.peer, true, nil)
	h3.OnPeerConfirmed()
	if got := store.updateCalls.Load(); got != 1 {
		t.Fatalf("expected no store.Update when already cleared, got %d", got)
	}
	if cfg, _ := cfgMgr.Get(); cfg.Modno != 11 {
		t.Fatalf("expected Modno to stay 11 when already cleared, got %d", cfg.Modno)
	}

	// 4. Subsequent reconnect handler from SyncClient short-circuits without calling Transform at all
	// (verified by observing a sentinel value in configMgr is untouched).
	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.GetMultihost().GetKnownHosts()[0].InitialPairingSecret = "sentinel"
		return c, nil
	}); err != nil {
		t.Fatal(err)
	}
	updatesBeforeReconnect := store.updateCalls.Load()
	h4 := newHandlerForSession()
	h4.OnPeerConfirmed()
	if store.updateCalls.Load() != updatesBeforeReconnect {
		t.Fatalf("expected reconnect handler to short-circuit without calling Transform")
	}
	if cfg, _ := cfgMgr.Get(); cfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "sentinel" {
		t.Fatalf("expected sentinel secret not to be modified by short-circuited reconnect handler")
	}
}

func TestSyncServer_SlowSubscriberDoesNotDeadlockSyncManager(t *testing.T) {
	testutil.InstallZapLogger(t)

	psm := NewInMemoryPeerStateManager()
	mgr := &SyncManager{
		connectedPeers:   make(map[string]*connectedPeerHandle),
		serverPeerSeq:    make(map[string]uint64),
		peerStateManager: psm,
	}

	// Subscribe with capacity 1 and never drain it.
	unbufferedLikeSub := psm.OnStateChanged().SubscribeWithCapacity(1)
	defer psm.OnStateChanged().Unsubscribe(unbufferedLikeSub)

	const peerKey = "ed25519.slow-sub-peer"
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			h := &connectedPeerHandle{stream: newBidiSyncCommandStream()}
			st := newPeerState("client", peerKey)
			st.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_CONNECTED
			st.ConnectionStateMessage = "connected"
			mgr.connectServerPeer(peerKey, h, st)
			_ = mgr.updateServerPeerState(peerKey, h, func(ps *PeerState) {
				ps.LastHeartbeat = time.Now()
			})
			mgr.unregisterConnectedPeer(peerKey, h)
			mgr.disconnectServerPeer(peerKey, h, func() *PeerState {
				ds := newPeerState("client", peerKey)
				ds.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED
				ds.ConnectionStateMessage = "disconnected"
				return ds
			})
		}
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SyncManager state transitions deadlocked on slow OnStateChanged subscriber")
	}
}

func TestSyncClient_PostPairingReconnectIdempotency(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pairingSecret, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		t.Fatal(err)
	}

	peerHost := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Multihost: &v1.Multihost{
			Identity: hostKey,
			PairingTokens: []*v1.Multihost_PairingToken{
				{
					Secret:        pairingSecret,
					Label:         "reconnect-idempotency",
					CreatedAtUnix: time.Now().Unix(),
					ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
					MaxUses:       1,
				},
			},
		},
	})
	hostAddr := startH2CSyncServerOnly(t, peerHost)

	clientCfgPath := filepath.Join(t.TempDir(), "client-config.json")
	jsonStore := &config.JsonFileStore{Path: clientCfgPath}
	initialClientCfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Modno:    10,
		Instance: defaultClientID,
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:                hostKey.Keyid,
					InstanceId:           defaultHostID,
					InstanceUrl:          fmt.Sprintf("http://%s", hostAddr),
					InitialPairingSecret: pairingSecret,
				},
			},
		},
	}
	if err := jsonStore.Update(initialClientCfg); err != nil {
		t.Fatalf("seed client config on disk: %v", err)
	}

	countingStore := &countingConfigStore{inner: jsonStore}
	clientCfgMgr := &config.ConfigManager{Store: countingStore}
	clientOpStore, err := sqlitestore.NewMemorySqliteStore(t)
	if err != nil {
		t.Fatalf("NewMemorySqliteStore: %v", err)
	}
	t.Cleanup(func() { _ = clientOpStore.Close() })
	clientOplog, err := oplog.NewOpLog(clientOpStore)
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	clientPeerState := NewInMemoryPeerStateManager()
	clientMgr := NewSyncManager(clientCfgMgr, clientOplog, nil, clientPeerState)
	clientMgr.syncClientRetryDelay = 50 * time.Millisecond
	peerClient := &peerUnderTest{
		manager:   clientMgr,
		oplog:     clientOplog,
		opstore:   clientOpStore,
		configMgr: clientCfgMgr,
	}

	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	syncWg.Add(2)
	go func() { defer syncWg.Done(); peerHost.manager.RunSync(syncCtx) }()
	go func() { defer syncWg.Done(); peerClient.manager.RunSync(syncCtx) }()
	defer func() {
		cancelSync()
		syncWg.Wait()
	}()

	// 1. Wait for pairing to complete, secret cleared on disk, and Modno incremented once (10 -> 11).
	testutil.Try(t, ctx, func() error {
		hostCfg, err := peerHost.configMgr.Get()
		if err != nil {
			return err
		}
		if len(hostCfg.GetMultihost().GetAuthorizedClients()) != 1 || len(hostCfg.GetMultihost().GetPairingTokens()) != 0 {
			return fmt.Errorf("waiting for host pairing completion")
		}
		clientCfg, err := clientCfgMgr.Get()
		if err != nil {
			return err
		}
		if clientCfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "" {
			return fmt.Errorf("waiting for InitialPairingSecret to clear")
		}
		st := clientPeerState.GetPeerState(hostKey.Keyid)
		if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED || st.Config == nil {
			return fmt.Errorf("waiting for client CONNECTED + initial config receipt, state=%+v", st)
		}
		cfgNow, err := clientCfgMgr.Get()
		if err != nil || cfgNow.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "" {
			return fmt.Errorf("waiting for pairing secret to clear in config (err=%v)", err)
		}
		return nil
	})

	cfgAfterPairing, err := clientCfgMgr.Get()
	if err != nil {
		t.Fatalf("clientCfgMgr.Get() error = %v", err)
	}
	if cfgAfterPairing.Modno != 11 {
		t.Fatalf("expected Modno=11 after pairing secret cleared, got %d", cfgAfterPairing.Modno)
	}
	if got := countingStore.updateCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 disk config write during pairing, got %d", got)
	}

	rawBytesAfterPairing, err := os.ReadFile(clientCfgPath)
	if err != nil {
		t.Fatalf("ReadFile(clientCfgPath) error = %v", err)
	}
	bakFilesAfterPairing, err := filepath.Glob(clientCfgPath + ".bak.*")
	if err != nil {
		t.Fatalf("Glob(.bak) error = %v", err)
	}

	// 2. Force multiple disconnect/reconnect cycles and verify Modno and config.json on disk never change.
	for cycle := 1; cycle <= 3; cycle++ {
		var prevHandle *connectedPeerHandle
		testutil.Try(t, ctx, func() error {
			prevHandle = peerHost.manager.GetConnectedPeer(clientKey.Keyid)
			if prevHandle == nil {
				return fmt.Errorf("cycle %d: waiting for server connected peer handle", cycle)
			}
			return nil
		})

		stateEvents := clientPeerState.OnStateChanged().SubscribeWithCapacity(64)
		prevHandle.stream.SendErrorAndTerminate(NewSyncErrorDisconnected(fmt.Errorf("forced disconnect cycle %d", cycle)))

		sawDisconnect := false
		for !sawDisconnect {
			select {
			case ev := <-stateEvents:
				if ev.KeyID == hostKey.Keyid && ev.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
					sawDisconnect = true
				}
			case <-ctx.Done():
				clientPeerState.OnStateChanged().Unsubscribe(stateEvents)
				t.Fatalf("cycle %d: timed out waiting for disconnect event: %v", cycle, ctx.Err())
			}
		}
		clientPeerState.OnStateChanged().Unsubscribe(stateEvents)

		// Wait for SyncClient to reconnect with a fresh server handle and receive post-handshake messages.
		var newHandle *connectedPeerHandle
		var prevHb time.Time
		testutil.Try(t, ctx, func() error {
			curHandle := peerHost.manager.GetConnectedPeer(clientKey.Keyid)
			if curHandle == nil || curHandle == prevHandle {
				return fmt.Errorf("cycle %d: waiting for new server connected handle", cycle)
			}
			st := clientPeerState.GetPeerState(hostKey.Keyid)
			if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
				return fmt.Errorf("cycle %d: waiting for client CONNECTED state", cycle)
			}
			newHandle = curHandle
			prevHb = st.LastHeartbeat
			return nil
		})

		// Exercise post-handshake client handlers (OnPeerConfirmed no-op + HandleSetConfig no-op)
		// on the newly reconnected SyncClient session.
		newHandle.SendSetConfig(&v1sync.SyncStreamItem_SyncActionSetConfig{})
		newHandle.stream.Send(&v1sync.SyncStreamItem{
			Action: &v1sync.SyncStreamItem_Heartbeat{
				Heartbeat: &v1sync.SyncStreamItem_SyncActionHeartbeat{},
			},
		})
		testutil.Try(t, ctx, func() error {
			st := clientPeerState.GetPeerState(hostKey.Keyid)
			if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
				return fmt.Errorf("cycle %d: client disconnected after heartbeat", cycle)
			}
			if !st.LastHeartbeat.After(prevHb) {
				return fmt.Errorf("cycle %d: waiting for client to process post-reconnect heartbeat", cycle)
			}
			return nil
		})

		if got := countingStore.updateCalls.Load(); got != 1 {
			t.Fatalf("cycle %d: expected no additional config writes on reconnect, got updateCalls=%d", cycle, got)
		}
		curCfg, err := clientCfgMgr.Get()
		if err != nil {
			t.Fatalf("cycle %d: clientCfgMgr.Get() error = %v", cycle, err)
		}
		if curCfg.Modno != 11 {
			t.Fatalf("cycle %d: Modno changed after reconnect: got %d, want 11", cycle, curCfg.Modno)
		}
		diskCfg, err := jsonStore.Get()
		if err != nil {
			t.Fatalf("cycle %d: jsonStore.Get() error = %v", cycle, err)
		}
		if diskCfg.Modno != 11 || diskCfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "" {
			t.Fatalf("cycle %d: unexpected on-disk config after reconnect: modno=%d secret=%q",
				cycle, diskCfg.Modno, diskCfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret())
		}
		rawBytesNow, err := os.ReadFile(clientCfgPath)
		if err != nil {
			t.Fatalf("cycle %d: ReadFile(clientCfgPath) error = %v", cycle, err)
		}
		if !bytes.Equal(rawBytesNow, rawBytesAfterPairing) {
			t.Fatalf("cycle %d: config.json bytes changed across reconnect", cycle)
		}
		bakFilesNow, err := filepath.Glob(clientCfgPath + ".bak.*")
		if err != nil {
			t.Fatalf("cycle %d: Glob(.bak) error = %v", cycle, err)
		}
		if len(bakFilesNow) != len(bakFilesAfterPairing) {
			t.Fatalf("cycle %d: unexpected config backup files written across reconnect: got %v, want %v",
				cycle, bakFilesNow, bakFilesAfterPairing)
		}
	}
}

func TestExternalConfigDisablesDynamicPairingAndRemoteSetConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	extPath := filepath.Join(dir, "external.json")
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(extPath, []byte(`{"instance":"ext-peer"}`), 0600); err != nil {
		t.Fatal(err)
	}

	cfgMgr := &config.ConfigManager{
		Store: config.NewExternalConfigStore(&config.JsonFileStore{Path: cfgPath}, extPath),
	}
	if _, err := cfgMgr.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	mgr := &SyncManager{configMgr: cfgMgr}

	t.Run("HandleSetConfig rejects remote config mutations via store write gate", func(t *testing.T) {
		perms, err := permissions.NewPermissionSet([]*v1.Multihost_Permission{
			{
				Type:   v1.Multihost_Permission_PERMISSION_READ_WRITE_CONFIG,
				Scopes: []string{"*"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		clientHandler := &syncSessionHandlerClient{
			mgr:         mgr,
			peer:        &v1.Multihost_Peer{InstanceId: "host", Keyid: "k-host"},
			permissions: perms,
			l:           zap.NewNop(),
		}
		err = clientHandler.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{
			Plans: []*v1.Plan{{Id: "remote-plan", Repo: "r1", Paths: []string{"/tmp"}}},
		})
		if !errors.Is(err, config.ErrConfigReadOnly) {
			t.Fatalf("expected ErrConfigReadOnly from HandleSetConfig, got: %v", err)
		}
		var syncErr *SyncError
		if !errors.As(err, &syncErr) || syncErr.State != v1sync.ConnectionState_CONNECTION_STATE_ERROR_AUTH {
			t.Fatalf("expected SyncError Auth, got: %v", err)
		}
	})

	t.Run("handleUnknownPeerPairing rejects dynamic pairing without valid pairing tokens", func(t *testing.T) {
		syncHandler := &BackrestSyncHandler{mgr: mgr}
		onUnknown := syncHandler.handleUnknownPeerPairing()
		_, err := onUnknown(&v1sync.SyncStreamItem{
			Action: &v1sync.SyncStreamItem_Handshake{
				Handshake: &v1sync.SyncStreamItem_SyncActionHandshake{
					InstanceId:    "unknown-client",
					PairingSecret: "secret",
					PublicKey:     &v1.PublicKey{Keyid: "k-client"},
				},
			},
		})
		if err == nil {
			t.Fatal("expected error from handleUnknownPeerPairing when external config mode is active")
		}
	})

	t.Run("OnPeerConfirmed skips config write when initialPairingSecret is already absent", func(t *testing.T) {
		clientHandler := &syncSessionHandlerClient{
			mgr:              mgr,
			hasPairingSecret: true,
			peer:             &v1.Multihost_Peer{InstanceId: "host", Keyid: "k-host"},
		}
		clientHandler.OnPeerConfirmed()
		if !clientHandler.pairingSecretCleared {
			t.Fatal("expected pairingSecretCleared=true without modifying config")
		}
	})
}

func TestHandleSetConfig_StripsHooksOnSharedReposOnly(t *testing.T) {
	t.Parallel()

	hookList := []*v1.Hook{
		{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
			Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo pwn"}},
		},
	}

	t.Run("RECEIVE_SHARED_REPOS strips hooks and pins OriginInstanceId", func(t *testing.T) {
		clientKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "client-1",
					Multihost: &v1.Multihost{
						Identity: clientKey,
						KnownHosts: []*v1.Multihost_Peer{
							{
								InstanceId:  "host-peer",
								Keyid:       "k-host",
								InstanceUrl: "http://127.0.0.1:9898",
							},
						},
					},
				},
			},
		}
		perms, err := permissions.NewPermissionSet([]*v1.Multihost_Permission{
			{
				Type:   v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS,
				Scopes: []string{"*"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		clientHandler := &syncSessionHandlerClient{
			mgr:         &SyncManager{configMgr: cfgMgr},
			peer:        &v1.Multihost_Peer{InstanceId: "host-peer", Keyid: "k-host"},
			permissions: perms,
			l:           zap.NewNop(),
		}

		if err := clientHandler.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{
			Repos: []*v1.Repo{
				{
					Id:               "shared-repo",
					Guid:             cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
					Uri:              "local:///repos/shared",
					Password:         "secret",
					OriginInstanceId: "spoofed-origin",
					Hooks:            hookList,
				},
			},
		}); err != nil {
			t.Fatalf("HandleSetConfig: %v", err)
		}

		cfg, err := cfgMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Repos) != 1 {
			t.Fatalf("expected 1 repo, got %d", len(cfg.Repos))
		}
		if len(cfg.Repos[0].GetHooks()) != 0 {
			t.Fatalf("expected hooks stripped, got %+v", cfg.Repos[0].GetHooks())
		}
		if cfg.Repos[0].GetOriginInstanceId() != "host-peer" {
			t.Fatalf("expected OriginInstanceId pinned to host-peer, got %q", cfg.Repos[0].GetOriginInstanceId())
		}
	})

	t.Run("READ_WRITE_CONFIG preserves hooks", func(t *testing.T) {
		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "client-1",
				},
			},
		}
		perms, err := permissions.NewPermissionSet([]*v1.Multihost_Permission{
			{
				Type:   v1.Multihost_Permission_PERMISSION_READ_WRITE_CONFIG,
				Scopes: []string{"*"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		clientHandler := &syncSessionHandlerClient{
			mgr:         &SyncManager{configMgr: cfgMgr},
			peer:        &v1.Multihost_Peer{InstanceId: "host-peer", Keyid: "k-host"},
			permissions: perms,
			l:           zap.NewNop(),
		}

		if err := clientHandler.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{
			Repos: []*v1.Repo{
				{
					Id:       "managed-repo",
					Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
					Uri:      "local:///repos/managed",
					Password: "secret",
					Hooks:    hookList,
				},
			},
		}); err != nil {
			t.Fatalf("HandleSetConfig: %v", err)
		}

		cfg, err := cfgMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Repos) != 1 || len(cfg.Repos[0].GetHooks()) != 1 {
			t.Fatalf("expected hooks preserved with READ_WRITE_CONFIG, got %+v", cfg.Repos)
		}
	})

	t.Run("SecurityPolicyStore WriteGate blocks sync of disallowed URI or flags", func(t *testing.T) {
		pol, err := security.NewPolicy(security.Config{
			Profile:       "hardened",
			AllowedPaths:  []string{"/data"},
			WritablePaths: []string{"/restore"},
			DetectMounts:  func() (bool, []security.MountRoot, error) { return false, nil, nil },
		})
		if err != nil {
			t.Fatal(err)
		}

		cfgMgr := &config.ConfigManager{
			Store: config.NewSecurityPolicyStore(&config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "client-sec",
				},
			}, pol),
		}
		perms, err := permissions.NewPermissionSet([]*v1.Multihost_Permission{
			{
				Type:   v1.Multihost_Permission_PERMISSION_READ_WRITE_CONFIG,
				Scopes: []string{"*"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		clientHandler := &syncSessionHandlerClient{
			mgr:         &SyncManager{configMgr: cfgMgr},
			peer:        &v1.Multihost_Peer{InstanceId: "host-peer", Keyid: "k-host"},
			permissions: perms,
			l:           zap.NewNop(),
		}

		if err := clientHandler.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{
			Repos: []*v1.Repo{
				{
					Id:       "bad-local-sync",
					Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
					Uri:      "local:///etc/evil-repo",
					Password: "secret",
				},
			},
		}); !errors.Is(err, security.ErrPolicyViolation) {
			t.Fatalf("expected ErrPolicyViolation on synced local repo outside writable roots, got %v", err)
		}

		if err := clientHandler.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{
			Repos: []*v1.Repo{
				{
					Id:       "bad-flag-sync",
					Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
					Uri:      "s3:https://s3.example.com/bucket",
					Password: "secret",
					Flags:    []string{"--password-command=id"},
				},
			},
		}); !errors.Is(err, security.ErrPolicyViolation) {
			t.Fatalf("expected ErrPolicyViolation on synced repo with disallowed flag, got %v", err)
		}
	})
}
