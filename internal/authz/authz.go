package authz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mrchypark/ternal/internal/auth"
	"github.com/mrchypark/ternal/internal/core"
)

const (
	ModeBuiltin  = "builtin"
	ModeExternal = "external"

	ActionAdmin     = "admin"
	ActionHostRead  = "host.read"
	ActionAccessSSH = "access.ssh"
	ActionRelay     = "access.relay"
	ActionDiscovery = "access.discovery"

	defaultTimeout = 5 * time.Second
	maxBodyBytes   = 64 << 10
)

// PolicyLister provides builtin policy lookup without coupling authz to store.
type PolicyLister interface {
	ListPolicies(ctx context.Context) ([]core.Policy, error)
}

// Config controls whether authorization uses Ternal's builtin policy table
// or delegates decisions to an external Policy Decision Point (PDP).
type Config struct {
	Mode        string
	URL         string
	BearerToken string
	Timeout     time.Duration
}

func ConfigFromEnv() (Config, error) {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("TERNAL_AUTHZ_MODE")))
	if mode == "" {
		mode = ModeBuiltin
	}
	if mode != ModeBuiltin && mode != ModeExternal {
		return Config{}, fmt.Errorf("TERNAL_AUTHZ_MODE must be %q or %q", ModeBuiltin, ModeExternal)
	}
	timeout := defaultTimeout
	if raw := strings.TrimSpace(os.Getenv("TERNAL_AUTHZ_TIMEOUT_SECONDS")); raw != "" {
		secs, err := strconv.Atoi(raw)
		if err != nil || secs < 1 || secs > 30 {
			return Config{}, fmt.Errorf("TERNAL_AUTHZ_TIMEOUT_SECONDS must be between 1 and 30")
		}
		timeout = time.Duration(secs) * time.Second
	}
	cfg := Config{
		Mode:        mode,
		URL:         strings.TrimSpace(os.Getenv("TERNAL_AUTHZ_URL")),
		BearerToken: os.Getenv("TERNAL_AUTHZ_BEARER_TOKEN"),
		Timeout:     timeout,
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if c.Mode != ModeBuiltin && c.Mode != ModeExternal {
		return fmt.Errorf("invalid authz mode %q", c.Mode)
	}
	if c.Mode == ModeExternal {
		if c.URL == "" {
			return errors.New("TERNAL_AUTHZ_URL is required when TERNAL_AUTHZ_MODE=external")
		}
		parsed, err := url.Parse(c.URL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("TERNAL_AUTHZ_URL must be an absolute http(s) URL")
		}
		host := parsed.Hostname()
		loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
		if parsed.Scheme != "https" && !loopback {
			return errors.New("TERNAL_AUTHZ_URL must use HTTPS outside loopback development")
		}
	}
	return nil
}

// DecisionRequest is sent as JSON to an external authorization engine (OPA or custom webhook).
type DecisionRequest struct {
	Action       string              `json:"action"`
	Principal    string              `json:"principal"`
	Subject      string              `json:"subject"`
	Issuer       string              `json:"issuer"`
	Groups       []string            `json:"groups,omitempty"`
	CustomClaims map[string][]string `json:"custom_claims,omitempty"`
	Host         *core.Host          `json:"host,omitempty"`
	SSHUser      string              `json:"ssh_user,omitempty"`
}

// Authorizer evaluates admin and host/SSH access permissions.
type Authorizer interface {
	Mode() string
	IsAdmin(ctx context.Context, identity *auth.AuthContext) (bool, error)
	AllowHostSSH(ctx context.Context, identity *auth.AuthContext, action string, host *core.Host, sshUser string) (bool, error)
	FilterVisibleHosts(ctx context.Context, identity *auth.AuthContext, hosts []core.Host) ([]core.Host, error)
}

func New(cfg Config, policies PolicyLister) (Authorizer, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Mode == ModeExternal {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		return &ExternalAuthorizer{
			url:         cfg.URL,
			bearerToken: cfg.BearerToken,
			client:      &http.Client{Timeout: timeout},
		}, nil
	}
	return &BuiltinAuthorizer{policies: policies}, nil
}

func userClaims(identity *auth.AuthContext) *core.UserClaims {
	return &core.UserClaims{
		Subject:      identity.User.PrincipalID(),
		Groups:       identity.User.Groups,
		CustomClaims: identity.User.CustomClaims,
	}
}

// BuiltinAuthorizer evaluates Ternal's local SQL policies and OIDC admin group.
type BuiltinAuthorizer struct {
	policies PolicyLister
}

func (b *BuiltinAuthorizer) Mode() string { return ModeBuiltin }

func (b *BuiltinAuthorizer) IsAdmin(_ context.Context, identity *auth.AuthContext) (bool, error) {
	return identity != nil && identity.IsAdmin, nil
}

func (b *BuiltinAuthorizer) AllowHostSSH(ctx context.Context, identity *auth.AuthContext, _ string, host *core.Host, sshUser string) (bool, error) {
	if identity == nil || host == nil {
		return false, nil
	}
	if identity.IsAdmin {
		return true, nil
	}
	policies, err := b.policies.ListPolicies(ctx)
	if err != nil {
		return false, err
	}
	claims := userClaims(identity)
	for i := range policies {
		if core.PolicyAllowsSSHUser(claims, host, &policies[i], sshUser) {
			return true, nil
		}
	}
	return false, nil
}

func (b *BuiltinAuthorizer) FilterVisibleHosts(ctx context.Context, identity *auth.AuthContext, hosts []core.Host) ([]core.Host, error) {
	if identity == nil {
		return nil, nil
	}
	if identity.IsAdmin {
		return hosts, nil
	}
	policies, err := b.policies.ListPolicies(ctx)
	if err != nil {
		return nil, err
	}
	return core.FilterVisibleHosts(userClaims(identity), hosts, policies), nil
}

// ExternalAuthorizer delegates authorization decisions to an external HTTP PDP (fail-closed).
type ExternalAuthorizer struct {
	url         string
	bearerToken string
	client      *http.Client
}

func (e *ExternalAuthorizer) Mode() string { return ModeExternal }

func (e *ExternalAuthorizer) IsAdmin(ctx context.Context, identity *auth.AuthContext) (bool, error) {
	if identity == nil {
		return false, nil
	}
	return e.decide(ctx, DecisionRequest{
		Action:       ActionAdmin,
		Principal:    identity.User.PrincipalID(),
		Subject:      identity.User.Subject,
		Issuer:       identity.User.Issuer,
		Groups:       identity.User.Groups,
		CustomClaims: identity.User.CustomClaims,
	})
}

func (e *ExternalAuthorizer) AllowHostSSH(ctx context.Context, identity *auth.AuthContext, action string, host *core.Host, sshUser string) (bool, error) {
	if identity == nil || host == nil {
		return false, nil
	}
	return e.decide(ctx, DecisionRequest{
		Action:       action,
		Principal:    identity.User.PrincipalID(),
		Subject:      identity.User.Subject,
		Issuer:       identity.User.Issuer,
		Groups:       identity.User.Groups,
		CustomClaims: identity.User.CustomClaims,
		Host:         host,
		SSHUser:      sshUser,
	})
}

func (e *ExternalAuthorizer) FilterVisibleHosts(ctx context.Context, identity *auth.AuthContext, hosts []core.Host) ([]core.Host, error) {
	if identity == nil || len(hosts) == 0 {
		return nil, nil
	}
	if admin, err := e.IsAdmin(ctx, identity); err == nil && admin {
		return hosts, nil
	}
	var visible []core.Host
	for i := range hosts {
		h := hosts[i]
		allowed, err := e.AllowHostSSH(ctx, identity, ActionHostRead, &h, h.SSHUser)
		if err != nil {
			return nil, err
		}
		if allowed {
			visible = append(visible, h)
		}
	}
	return visible, nil
}

func (e *ExternalAuthorizer) decide(ctx context.Context, input DecisionRequest) (bool, error) {
	// Wrap in both top-level fields and OPA-compatible "input" envelope?
	// Send clean DecisionRequest JSON; OPA policies can use input.action directly.
	body, err := json.Marshal(map[string]any{"input": input})
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if e.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+e.bearerToken)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("external authorizer request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodyBytes))
		return false, fmt.Errorf("external authorizer returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return false, fmt.Errorf("read external authorizer response: %w", err)
	}
	return parseDecision(raw)
}

func parseDecision(raw []byte) (bool, error) {
	var envelope struct {
		Allow  *bool           `json:"allow"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return false, fmt.Errorf("invalid external authorizer JSON: %w", err)
	}
	if envelope.Allow != nil {
		return *envelope.Allow, nil
	}
	if len(envelope.Result) > 0 {
		var allowed bool
		if err := json.Unmarshal(envelope.Result, &allowed); err == nil {
			return allowed, nil
		}
		var obj struct {
			Allow *bool `json:"allow"`
		}
		if err := json.Unmarshal(envelope.Result, &obj); err == nil && obj.Allow != nil {
			return *obj.Allow, nil
		}
	}
	return false, errors.New("external authorizer response missing boolean allow/result")
}
