package authz

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
