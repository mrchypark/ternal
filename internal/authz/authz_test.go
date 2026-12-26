package authz

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrchypark/ternal/internal/auth"
	"github.com/mrchypark/ternal/internal/core"
)

func TestConfigValidation(t *testing.T) {
	if err := (Config{Mode: ModeBuiltin}).Validate(); err != nil {
		t.Fatalf("builtin config rejected: %v", err)
	}
	if err := (Config{Mode: ModeExternal}).Validate(); err == nil {
		t.Fatal("external mode without URL must fail")
	}
	if err := (Config{Mode: ModeExternal, URL: "http://pdp.example.com/v1/data/ternal/allow"}).Validate(); err == nil {
		t.Fatal("non-loopback HTTP external URL must fail")
	}
	if err := (Config{Mode: ModeExternal, URL: "http://127.0.0.1:8181/v1/data/ternal/allow"}).Validate(); err != nil {
		t.Fatalf("loopback HTTP external URL rejected: %v", err)
	}
	if err := (Config{Mode: ModeExternal, URL: "https://pdp.example.com/v1/data/ternal/allow"}).Validate(); err != nil {
		t.Fatalf("HTTPS external URL rejected: %v", err)
	}
}

func TestExternalAuthorizerOPAAndWebhookAndFailClosed(t *testing.T) {
	var lastAuthHeader string
	var lastAction string
	pdp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuthHeader = r.Header.Get("Authorization")
		var env struct {
			Input DecisionRequest `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		lastAction = env.Input.Action
		switch env.Input.Action {
		case ActionAdmin:
			// OPA boolean result format
			_, _ = w.Write([]byte(`{"result": true}`))
		case ActionAccessSSH:
			// Webhook {"allow": ...} format
			if env.Input.SSHUser == "ops" {
				_, _ = w.Write([]byte(`{"allow": true}`))
			} else {
				_, _ = w.Write([]byte(`{"allow": false}`))
			}
		case ActionHostRead:
			// OPA object result format
			if env.Input.Host != nil && env.Input.Host.Name == "web-1" {
				_, _ = w.Write([]byte(`{"result": {"allow": true}}`))
			} else {
				_, _ = w.Write([]byte(`{"result": {"allow": false}}`))
			}
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer pdp.Close()

	az, err := New(Config{Mode: ModeExternal, URL: pdp.URL, BearerToken: "secret-pdp-token"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := &auth.AuthContext{
		User:    auth.UserClaims{Issuer: "https://idp.example", Subject: "alice", Groups: []string{"devs"}},
		IsAdmin: false,
	}
	ctx := context.Background()

	admin, err := az.IsAdmin(ctx, id)
	if err != nil || !admin {
		t.Fatalf("IsAdmin = (%v, %v), want (true, nil)", admin, err)
	}
	if lastAuthHeader != "Bearer secret-pdp-token" || lastAction != ActionAdmin {
		t.Fatalf("unexpected header=%q action=%q", lastAuthHeader, lastAction)
	}

	host := &core.Host{ID: "h1", Name: "web-1", SSHUser: "ops"}
	ok, err := az.AllowHostSSH(ctx, id, ActionAccessSSH, host, "ops")
	if err != nil || !ok {
		t.Fatalf("AllowHostSSH(ops) = (%v, %v), want (true, nil)", ok, err)
	}
	denied, err := az.AllowHostSSH(ctx, id, ActionAccessSSH, host, "root")
	if err != nil || denied {
		t.Fatalf("AllowHostSSH(root) = (%v, %v), want (false, nil)", denied, err)
	}

	// Fail-closed on PDP 500 error.
	if ok, err := az.AllowHostSSH(ctx, id, "unknown.action", host, "ops"); err == nil || ok {
		t.Fatalf("expected fail-closed error on PDP 500, got (%v, %v)", ok, err)
	}
}

func TestExternalAuthorizerFilterVisibleHostsPropagatesAdminErrorAndFilters(t *testing.T) {
	var calls atomic.Int32
	failingPDP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer failingPDP.Close()

	az, err := New(Config{Mode: ModeExternal, URL: failingPDP.URL, Timeout: time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := &auth.AuthContext{User: auth.UserClaims{Issuer: "https://idp.example", Subject: "bob"}}
	hosts := []core.Host{{ID: "h1", Name: "host-1", SSHUser: "ops"}, {ID: "h2", Name: "host-2", SSHUser: "ops"}}

	if _, err := az.FilterVisibleHosts(context.Background(), id, hosts); err == nil {
		t.Fatal("FilterVisibleHosts swallowed IsAdmin PDP error")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 PDP call when IsAdmin fails, got %d", got)
	}

	// Malformed JSON from PDP must fail closed.
	malformedPDP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`not-json`))
	}))
	defer malformedPDP.Close()
	azMalformed, err := New(Config{Mode: ModeExternal, URL: malformedPDP.URL, Timeout: time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := azMalformed.IsAdmin(context.Background(), id); err == nil || allowed {
		t.Fatalf("malformed PDP JSON = (%v, %v), want fail-closed error", allowed, err)
	}
}

func TestConfigFromEnvValidation(t *testing.T) {
	t.Setenv("TERNAL_AUTHZ_MODE", "external")
	t.Setenv("TERNAL_AUTHZ_URL", "http://remote-pdp.example.com/allow")
	t.Setenv("TERNAL_AUTHZ_TIMEOUT_SECONDS", "5")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("non-HTTPS remote TERNAL_AUTHZ_URL accepted")
	}

	t.Setenv("TERNAL_AUTHZ_URL", "https://remote-pdp.example.com/allow")
	t.Setenv("TERNAL_AUTHZ_TIMEOUT_SECONDS", "99")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("out-of-range TERNAL_AUTHZ_TIMEOUT_SECONDS accepted")
	}

	t.Setenv("TERNAL_AUTHZ_TIMEOUT_SECONDS", "5")
	cfg, err := ConfigFromEnv()
	if err != nil || cfg.Mode != ModeExternal || cfg.Timeout != 5*time.Second {
		t.Fatalf("valid ConfigFromEnv = (%#v, %v)", cfg, err)
	}
}
