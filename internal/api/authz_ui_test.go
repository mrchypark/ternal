package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mrchypark/ternal/internal/authz"
	"github.com/mrchypark/ternal/internal/store"
)

func TestUIToggleDisablesPortalRoutes(t *testing.T) {
	t.Setenv("TERNAL_DEV_HEADERS", "1")
	t.Setenv("TERNAL_UI_ENABLED", "false")
	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	srv := NewServer(s)
	if err := srv.ValidateRuntime("127.0.0.1:3000"); err != nil {
		t.Fatalf("ValidateRuntime with TERNAL_UI_ENABLED=false failed: %v", err)
	}
	router := srv.Router()

	for _, path := range []string{"/", "/assets/brand.css"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("GET %s with TERNAL_UI_ENABLED=false = %d, want 404", path, w.Code)
		}
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/oidc-config", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /auth/oidc-config = %d, want 200", w.Code)
	}
	var cfg map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["ui_enabled"] != false {
		t.Fatalf("oidc-config ui_enabled = %v, want false", cfg["ui_enabled"])
	}
}

func TestExternalAuthorizerModeEnforcesPDPAndDisablesBuiltinPolicies(t *testing.T) {
	pdp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var env struct {
			Input authz.DecisionRequest `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		switch env.Input.Action {
		case authz.ActionAdmin:
			if env.Input.Subject == "ext-admin" {
				_, _ = w.Write([]byte(`{"allow": true}`))
			} else {
				_, _ = w.Write([]byte(`{"allow": false}`))
			}
		case authz.ActionHostRead:
			if env.Input.Subject == "ext-user" && env.Input.Host != nil && env.Input.Host.Name == "allowed-host" {
				_, _ = w.Write([]byte(`{"result": true}`))
			} else {
				_, _ = w.Write([]byte(`{"result": false}`))
			}
		default:
			_, _ = w.Write([]byte(`{"allow": false}`))
		}
	}))
	defer pdp.Close()

	t.Setenv("TERNAL_DEV_HEADERS", "1")
	t.Setenv("TERNAL_AUTHZ_MODE", "external")
	t.Setenv("TERNAL_AUTHZ_URL", pdp.URL)
	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	srv := NewServer(s)
	if err := srv.ValidateRuntime("127.0.0.1:3000"); err != nil {
		t.Fatalf("ValidateRuntime external authz failed: %v", err)
	}
	router := srv.Router()

	// Seed two hosts via store.
	if _, err := s.CreateHost(context.Background(), store.NewHost{Name: "allowed-host", EndpointID: "ep-1", SSHUser: "ops"}, "system"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateHost(context.Background(), store.NewHost{Name: "denied-host", EndpointID: "ep-2", SSHUser: "ops"}, "system"); err != nil {
		t.Fatal(err)
	}

	// ext-admin (even without X-Ternal-Admin header!) is granted admin by external PDP,
	// and /policies returns 501 Not Implemented in external mode.
	reqPol := httptest.NewRequest(http.MethodGet, "/policies", nil)
	reqPol.Header.Set("X-Ternal-User", "ext-admin")
	wPol := httptest.NewRecorder()
	router.ServeHTTP(wPol, reqPol)
	if wPol.Code != http.StatusNotImplemented {
		t.Fatalf("GET /policies in external mode = %d %q, want 501", wPol.Code, wPol.Body.String())
	}

	// ext-user sees ONLY allowed-host via external PDP FilterVisibleHosts.
	reqHosts := httptest.NewRequest(http.MethodGet, "/hosts", nil)
	reqHosts.Header.Set("X-Ternal-User", "ext-user")
	wHosts := httptest.NewRecorder()
	router.ServeHTTP(wHosts, reqHosts)
	if wHosts.Code != http.StatusOK {
		t.Fatalf("GET /hosts = %d %q", wHosts.Code, wHosts.Body.String())
	}
	if !strings.Contains(wHosts.Body.String(), "allowed-host") || strings.Contains(wHosts.Body.String(), "denied-host") {
		t.Fatalf("unexpected visible hosts: %s", wHosts.Body.String())
	}

	// ext-user cannot create hosts (403 from external PDP).
	reqCreate := httptest.NewRequest(http.MethodPost, "/hosts", strings.NewReader(`{"name":"new-host","endpoint_id":"ep-3","ssh_user":"ops"}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.Header.Set("X-Ternal-User", "ext-user")
	reqCreate.Header.Set("X-CSRF-Token", "dev-csrf")
	wCreate := httptest.NewRecorder()
	router.ServeHTTP(wCreate, reqCreate)
	if wCreate.Code != http.StatusForbidden {
		t.Fatalf("POST /hosts as non-admin in external mode = %d, want 403", wCreate.Code)
	}
}

func TestEndpointDiscoveryAndSSHConfigRoutes(t *testing.T) {
	t.Setenv("TERNAL_DEV_HEADERS", "1")
	t.Setenv("TERNAL_UI_ENABLED", "false")
	t.Setenv("TERNAL_AUTHZ_MODE", "builtin")

	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	endpointID := strings.Repeat("a", 64)
	expires := time.Now().Add(time.Hour).Unix()
	token, err := s.CreateManufacturingToken(context.Background(), "", &expires, "system")
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	device, err := s.EnrollDevice(context.Background(), token.Token, endpointID, "edge-ha-1", "test", "SHA256:"+strings.Repeat("A", 43), base64.StdEncoding.EncodeToString(pub), "ops", 22, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateEndpointDiscovery(context.Background(), device.HostID, []string{"10.0.0.5:443"}, []string{"https://relay.example.com"}); err != nil {
		t.Fatal(err)
	}

	router := NewServer(s).Router()

	// Discovery must succeed by host ID.
	req := httptest.NewRequest(http.MethodGet, "/access/discovery/"+device.HostID, nil)
	req.Header.Set("X-Ternal-User", "local-admin")
	req.Header.Set("X-Ternal-Groups", "ternal-admins")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /access/discovery/%s = %d %q, want 200", device.HostID, w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "https://relay.example.com") {
		t.Fatalf("GET /access/discovery/%s missing relay URL: %s", device.HostID, w.Body.String())
	}

	// /access/ssh-config must return 200 with a valid Host block.
	reqCfg := httptest.NewRequest(http.MethodGet, "/access/ssh-config", nil)
	reqCfg.Header.Set("X-Ternal-User", "local-admin")
	reqCfg.Header.Set("X-Ternal-Groups", "ternal-admins")
	wCfg := httptest.NewRecorder()
	router.ServeHTTP(wCfg, reqCfg)
	if wCfg.Code != http.StatusOK {
		t.Fatalf("GET /access/ssh-config = %d %q, want 200", wCfg.Code, wCfg.Body.String())
	}
	if !strings.Contains(wCfg.Body.String(), "Host edge-ha-1") {
		t.Fatalf("GET /access/ssh-config missing host entry: %s", wCfg.Body.String())
	}
}
