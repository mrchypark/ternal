package store

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mrchypark/rhiza/pkg/managedruntime"
	"github.com/mrchypark/rhiza/pkg/managedsql"
	"github.com/mrchypark/rhiza/pkg/network"
	"github.com/mrchypark/rhiza/pkg/operator"
)

type handoffApp struct{ challengeApp }

func (*handoffApp) AuthorizeGuardAdmin(auth string) error {
	if auth != "Bearer fixture-operator" {
		return managedsql.ErrGuardProbeForbidden
	}
	return nil
}

// Signal that the SDK has taken the queued write rather than dispatching it locally.
type queuedBody struct {
	io.Reader
	read chan struct{}
}

func (b *queuedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		close(b.read)
	}
	return n, err
}

func TestLiveHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := &Store{db: &rhizaSQL{db: &handoffApp{}}}
	blue := s.WithLiveHandoff(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	control := func(path, auth string, want int, targets ...string) {
		t.Helper()
		payload := map[string]any{"operation": strings.Repeat("a", 64), "targetUID": "green"}
		if targets != nil {
			payload["targets"] = targets
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(string(body)))
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		blue.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: status %d, want %d", path, w.Code, want)
		}
	}
	const auth = "Bearer fixture-operator"
	for _, path := range []string{"/recovery/drain", "/recovery/drain-abort", "/recovery/handoff"} {
		control(path, "Bearer invalid", 403)
		control("/%72"+path[2:], auth, 403)
	}
	control("/recovery/drain", auth, 200)
	for _, path := range []string{"/ready", "/health"} {
		w := httptest.NewRecorder()
		blue.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
		if w.Code != 204 {
			t.Fatalf("%s during drain: status %d", path, w.Code)
		}
	}
	green := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/hosts":
			_, _ = io.Copy(w, r.Body)
		case r.Method == http.MethodGet && r.URL.Path == "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: ready\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer green.Close()
	body := &queuedBody{Reader: strings.NewReader("queued"), read: make(chan struct{})}
	write := httptest.NewRequestWithContext(ctx, http.MethodPost, "/hosts", body)
	result := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		blue.ServeHTTP(result, write)
	}()
	select {
	case <-body.read:
	case <-done:
		t.Fatal("write completed on Blue during drain")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	control("/recovery/handoff", auth, 200, green.Listener.Addr().String())
	<-done
	if result.Code != 200 || result.Body.String() != "queued" {
		t.Fatalf("queued write: %d %q", result.Code, result.Body.String())
	}
	server := httptest.NewServer(blue)
	defer server.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || line != "event: ready\n" {
		t.Fatalf("forwarded SSE: %q, %v", line, err)
	}
}

// Exercise the real SDK HTTP middleware. The stub stands in for the host's
// quorum read only; this is not a cluster recovery test.
type challengeApp struct {
	managedruntime.App
	calls int
}

func (a *challengeApp) GuardProbe(_ context.Context, auth, nonce string) (network.RecoveryProbe, error) {
	a.calls++
	if auth != "Bearer fixture-operator" {
		return network.RecoveryProbe{}, managedsql.ErrGuardProbeForbidden
	}
	if nonce != strings.Repeat("a", 64) {
		return network.RecoveryProbe{}, errors.New("no quorum")
	}
	return network.RecoveryProbe{Nonce: nonce}, nil
}

func TestGuardProbeRouting(t *testing.T) {
	app := &challengeApp{}
	s := &Store{db: &rhizaSQL{db: app}}
	h := s.WithLiveHandoff(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	const path = "/recovery/probe?nonce="
	url := path + strings.Repeat("a", 64)
	for _, tc := range []struct {
		path, auth    string
		status, calls int
	}{
		{"/ready", "", 204, 0},
		{url, "", 403, 0},
		{url + "&nonce=x", "Bearer fixture-operator", 403, 0},
		{url, "Bearer ternal-admin", 403, 1},
		{path + strings.Repeat("b", 64), "Bearer fixture-operator", 503, 1},
		{url, "Bearer fixture-operator", 200, 1},
	} {
		app.calls = 0
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil)
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || app.calls != tc.calls {
			t.Fatalf("%s: status %d calls %d, want %d/%d", tc.path, w.Code, app.calls, tc.status, tc.calls)
		}
		if tc.status == 200 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("probe response must not be cached")
		}
	}
}

func TestGuardServiceRejectsDirectMode(t *testing.T) {
	t.Setenv("TERNAL_GUARD_SERVICE", "ternal")
	t.Setenv("TERNAL_DATA_DIR", t.TempDir())
	if s, err := OpenFromEnv(t.Context()); err == nil {
		s.Close()
		t.Fatal("guard binding started a direct writer")
	} else if !strings.Contains(err.Error(), "TERNAL_GUARD_SERVICE") {
		t.Fatal(err)
	}
}

func TestManagedAzureStorageBinding(t *testing.T) {
	const endpoint = "https://fixture.blob.core.usgovcloudapi.net"
	const connection = "AccountName=fixture;AccountKey=YQ==;"
	for _, key := range []string{"TENANT_ID", "CLIENT_ID", "CLIENT_SECRET", "STORAGE_ACCOUNT_KEY", "CONNECTION_STRING", "USER_ASSIGNED_ID", "EMULATOR"} {
		t.Setenv("TERNAL_OBJECT_STORE_AZURE_"+key, "")
	}
	t.Setenv("TERNAL_GUARD_SERVICE", "ternal")
	t.Setenv("TERNAL_OBJECT_STORE_AZURE_STORAGE_ACCOUNT", "fixture")
	t.Setenv("TERNAL_OBJECT_STORE_PROVIDER", "azure")
	t.Setenv("TERNAL_OBJECT_STORE_BUCKET", "archive")
	t.Setenv("TERNAL_OBJECT_STORE_PREFIX", "managed/fixture")
	t.Setenv("TERNAL_OBJECT_STORE_REGION", "")
	t.Setenv("TERNAL_OBJECT_STORE_ENDPOINT", "")
	t.Setenv("TERNAL_OBJECT_STORE_INSECURE", "false")
	for _, tc := range []struct {
		name, url, suffix, conn string
		wantErr                 bool
	}{
		{"default", "", "", "", false},
		{"explicit suffix", endpoint, "blob.core.usgovcloudapi.net", "", false},
		{"connection URL", endpoint, "", connection + "BlobEndpoint=" + endpoint, false},
		{"connection suffix", endpoint, "", connection + "EndpointSuffix=core.usgovcloudapi.net", false},
		{"wrong default", endpoint, "", "", true},
		{"wrong connection URL", "", "", connection + "BlobEndpoint=" + endpoint, true},
		{"ambiguous connection", endpoint, "", connection + "BlobEndpoint=" + endpoint + ";BlobEndpoint=" + endpoint, true},
		{"invalid declaration", "http://fixture.blob.core.windows.net", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TERNAL_OBJECT_STORE_AZURE_BLOB_ENDPOINT", tc.url)
			p := operator.V1Alpha2RuntimeProfile{
				ApplicationProtocol: "rhiza-managed-request-append-only/v1",
				Service:             "ternal",
			}
			p.Storage.ObjStoreProvider = "azure"
			p.Storage.ObjStoreBucket = "archive"
			p.Storage.ObjStorePrefix = "managed/fixture"
			p.Storage.ObjStoreDurability = "before-ack"
			p.Storage.AdminToken = strings.Repeat("o", 32)
			p.Storage.ObjStoreAzureStorageAccount = "fixture"
			p.Storage.ObjStoreEndpoint = tc.suffix
			p.Storage.ObjStoreAzureConnectionString = tc.conn
			if err := matchManagedStorage(p); (err != nil) != tc.wantErr {
				t.Fatalf("matchManagedStorage error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestManagedGuardStorageBinding(t *testing.T) {
	t.Setenv("TERNAL_GUARD_SERVICE", "ternal")
	t.Setenv("TERNAL_OBJECT_STORE_BUCKET", "archive")
	t.Setenv("TERNAL_OBJECT_STORE_ENDPOINT", "s3.invalid:9000")
	t.Setenv("TERNAL_OBJECT_STORE_PREFIX", "managed/fixture")
	t.Setenv("TERNAL_OBJECT_STORE_PROVIDER", "s3")
	t.Setenv("TERNAL_OBJECT_STORE_REGION", "")
	t.Setenv("TERNAL_OBJECT_STORE_INSECURE", "false")
	t.Setenv("TERNAL_DATA_ADMIN_TOKEN", strings.Repeat("t", 32))
	p := operator.V1Alpha2RuntimeProfile{
		ApplicationProtocol: "rhiza-managed-request-append-only/v1",
		Service:             "ternal",
	}
	p.Storage.ObjStoreProvider = "s3"
	p.Storage.ObjStoreBucket = "archive"
	p.Storage.ObjStoreEndpoint = "s3.invalid:9000"
	p.Storage.ObjStorePrefix = "managed/fixture"
	p.Storage.ObjStoreDurability = "before-ack"
	p.Storage.AdminToken = strings.Repeat("o", 32)
	if err := matchManagedStorage(p); err != nil {
		t.Fatal(err)
	}
	t.Run("ordinary chart", func(t *testing.T) {
		t.Setenv("TERNAL_GUARD_SERVICE", "")
		if err := os.Unsetenv("TERNAL_GUARD_SERVICE"); err != nil {
			t.Fatal(err)
		}
		if matchManagedStorage(p) == nil {
			t.Fatal("ordinary chart accepted guarded profile")
		}
		ordinary := p
		ordinary.Service = ""
		ordinary.WriterImage = ""
		ordinary.Policy = operator.AutoPolicy{}
		if err := matchManagedStorage(ordinary); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("empty service", func(t *testing.T) {
		t.Setenv("TERNAL_GUARD_SERVICE", "")
		if matchManagedStorage(p) == nil {
			t.Fatal("empty expected service accepted")
		}
	})
	for name, mutate := range map[string]func(*operator.V1Alpha2RuntimeProfile){
		"wrong service": func(p *operator.V1Alpha2RuntimeProfile) { p.Service = "unrelated" },
		"missing guard": func(p *operator.V1Alpha2RuntimeProfile) {
			p.Service = ""
			p.WriterImage = ""
			p.Policy = operator.AutoPolicy{}
		},
		"physical prefix": func(p *operator.V1Alpha2RuntimeProfile) { p.Storage.ObjStorePrefix += "/generation" },
		"reused token":    func(p *operator.V1Alpha2RuntimeProfile) { p.Storage.AdminToken = strings.Repeat("t", 32) },
		"weak token":      func(p *operator.V1Alpha2RuntimeProfile) { p.Storage.AdminToken = "weak" },
		"async":           func(p *operator.V1Alpha2RuntimeProfile) { p.Storage.ObjStoreDurability = "async" },
		"loss allowed":    func(p *operator.V1Alpha2RuntimeProfile) { p.Policy.AllowDataLoss = true },
	} {
		t.Run(name, func(t *testing.T) {
			bad := p
			mutate(&bad)
			if err := matchManagedStorage(bad); err == nil {
				t.Fatal("unsafe managed storage binding accepted")
			}
		})
	}
}
