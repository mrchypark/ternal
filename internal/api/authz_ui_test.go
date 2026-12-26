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

func TestJWTAuthModeEndToEndWithoutSessionKeyOrClientSecret(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var idp *httptest.Server
	idp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": idp.URL, "jwks_uri": idp.URL + "/jwks",
				"id_token_signing_alg_values_supported": []string{"EdDSA"},
			})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
				"kty": "OKP", "crv": "Ed25519", "use": "sig", "alg": "EdDSA", "kid": "jwt-test",
				"x": base64.RawURLEncoding.EncodeToString(pub),
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()

	t.Setenv("TERNAL_DEV_HEADERS", "0")
	t.Setenv("TERNAL_AUTH_MODE", "jwt")
	t.Setenv("TERNAL_OIDC_ISSUER", idp.URL)
	t.Setenv("TERNAL_OIDC_CLIENT_ID", "ternal")
	t.Setenv("TERNAL_OIDC_CLIENT_SECRET", "")
	t.Setenv("TERNAL_OIDC_REDIRECT_URL", "")
	t.Setenv("TERNAL_SESSION_KEY", "")
	t.Setenv("TERNAL_UI_ENABLED", "false")

	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	srv := NewServer(s)
	if err := srv.ValidateRuntime("127.0.0.1:3000"); err != nil {
		t.Fatalf("ValidateRuntime in jwt mode failed without session key/client secret: %v", err)
	}
	router := srv.Router()

	// /auth/oidc-config advertises auth_mode=jwt.
	wCfg := httptest.NewRecorder()
	router.ServeHTTP(wCfg, httptest.NewRequest(http.MethodGet, "/auth/oidc-config", nil))
	if wCfg.Code != http.StatusOK || !strings.Contains(wCfg.Body.String(), `"auth_mode":"jwt"`) {
		t.Fatalf("GET /auth/oidc-config = %d %q", wCfg.Code, wCfg.Body.String())
	}

	// Session login endpoints return 501 Not Implemented in jwt mode.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/auth/login"},
		{http.MethodPost, "/auth/device/start"},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != http.StatusNotImplemented {
			t.Fatalf("%s %s in jwt mode = %d, want 501", tc.method, tc.path, w.Code)
		}
	}

	// Sign an EdDSA JWT with admin group.
	header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "kid": "jwt-test", "typ": "JWT"})
	payload, _ := json.Marshal(map[string]any{
		"iss": idp.URL, "sub": "goauthy-admin", "aud": "ternal",
		"exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(),
		"groups": []string{"ternal-admins"},
	})
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	jwtToken := unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(unsigned)))

	// POST /hosts with Bearer JWT and NO CSRF header succeeds.
	reqCreate := httptest.NewRequest(http.MethodPost, "/hosts", strings.NewReader(`{"name":"jwt-host-1","endpoint_id":"`+strings.Repeat("e", 64)+`","ssh_user":"ops"}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.Header.Set("Authorization", "Bearer "+jwtToken)
	wCreate := httptest.NewRecorder()
	router.ServeHTTP(wCreate, reqCreate)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("POST /hosts with Bearer JWT = %d %q, want 201", wCreate.Code, wCreate.Body.String())
	}
}
