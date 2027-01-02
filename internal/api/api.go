package api

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/mrchypark/ternal/internal/auth"
	"github.com/mrchypark/ternal/internal/authz"
	"github.com/mrchypark/ternal/internal/core"
	"github.com/mrchypark/ternal/internal/deviceauth"
	"github.com/mrchypark/ternal/internal/store"
	"golang.org/x/crypto/ssh"
)

var errDeviceStoreUnavailable = errors.New("device state unavailable")

type Server struct {
	store        *store.Store
	auth         auth.OIDCConfig
	oidc         *auth.OIDCClient
	oidcErr      error
	authz        authz.Authorizer
	uiEnabled    bool
	sessionKey   string
	relayToken   string
	sessionTTL   time.Duration
	devHeaders   bool
	configErr    error
	readyLogMu   sync.Mutex
	lastReadyErr string
	lastReadyLog time.Time
}

func parseUIEnabled() (bool, error) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("TERNAL_UI_ENABLED")))
	if raw == "" {
		return uiCompiledIn, nil
	}
	switch raw {
	case "1", "true", "yes", "on":
		if !uiCompiledIn {
			return false, errors.New("TERNAL_UI_ENABLED=true is not supported in headless builds")
		}
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid TERNAL_UI_ENABLED %q (expected true or false)", raw)
	}
}

func NewServer(s *store.Store) *Server {
	config := auth.OIDCConfigFromEnv()
	oidcClient, oidcErr := auth.NewOIDCClient(config)
	sessionKey := os.Getenv("TERNAL_SESSION_KEY")
	var configErr error
	if sessionKey == "" {
		sessionKey, _ = auth.NewRandomToken(48)
	} else if len(sessionKey) < 32 {
		configErr = fmt.Errorf("TERNAL_SESSION_KEY must be at least 32 bytes")
	}
	devHeaders := os.Getenv("TERNAL_DEV_HEADERS") == "1"
	sessionTTL := time.Hour
	if raw := os.Getenv("TERNAL_SESSION_TTL_SECONDS"); raw != "" {
		seconds, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || seconds < 60 || seconds > 3600 {
			configErr = fmt.Errorf("TERNAL_SESSION_TTL_SECONDS must be between 60 and 3600")
		} else {
			sessionTTL = time.Duration(seconds) * time.Second
		}
	}
	uiEnabled, uiErr := parseUIEnabled()
	if uiErr != nil && configErr == nil {
		configErr = uiErr
	}
	azCfg, azErr := authz.ConfigFromEnv()
	var az authz.Authorizer
	if azErr != nil {
		if configErr == nil {
			configErr = azErr
		}
		az, _ = authz.New(authz.Config{Mode: authz.ModeBuiltin}, s)
	} else {
		az, azErr = authz.New(azCfg, s)
		if azErr != nil && configErr == nil {
			configErr = azErr
		}
	}
	return &Server{
		store:      s,
		auth:       config,
		oidc:       oidcClient,
		oidcErr:    oidcErr,
		authz:      az,
		uiEnabled:  uiEnabled,
		sessionKey: sessionKey,
		relayToken: os.Getenv("TERNAL_RELAY_ACCESS_TOKEN"),
		sessionTTL: sessionTTL,
		devHeaders: devHeaders,
		configErr:  configErr,
	}
}

func (s *Server) ValidateRuntime(bind string) error {
	if s.configErr != nil {
		return s.configErr
	}
	host, _, err := net.SplitHostPort(bind)
	if err != nil {
		return fmt.Errorf("invalid TERNAL_BIND: %w", err)
	}
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if s.devHeaders && !loopback {
		return fmt.Errorf("TERNAL_DEV_HEADERS requires a loopback bind")
	}
	if !s.devHeaders {
		if s.auth.EffectiveMode() != auth.AuthModeJWT && os.Getenv("TERNAL_SESSION_KEY") == "" {
			return fmt.Errorf("TERNAL_SESSION_KEY is required")
		}
		if s.oidcErr != nil {
			return fmt.Errorf("invalid OIDC configuration: %w", s.oidcErr)
		}
	}
	// The relay token is read only by the relay listener, so only a deployment
	// that serves one has to carry it. Requiring it unconditionally kept the
	// default chart render (managed relay disabled) from ever starting.
	if os.Getenv("TERNAL_RELAY_BIND") != "" && len(s.relayToken) < 32 {
		return fmt.Errorf("TERNAL_RELAY_ACCESS_TOKEN must be at least 32 bytes")
	}
	return nil
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(middleware.RequestID)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
			w.Header().Set("Referrer-Policy", "strict-origin")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			next.ServeHTTP(w, r)
		})
	})
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			next.ServeHTTP(w, r)
		})
	})
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   allowedOrigins(),
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: true,
		MaxAge:           300,
	}))
	jwtOnly := s.auth.EffectiveMode() == auth.AuthModeJWT
	authOpts := auth.AuthMiddlewareOptions{
		SessionKey:     s.sessionKey,
		DevHeaders:     s.devHeaders,
		AdminGroup:     s.auth.AdminGroup,
		ExpectedIssuer: s.auth.Issuer,
		JWTOnly:        jwtOnly,
	}
	if s.oidc != nil {
		authOpts.VerifyBearer = s.oidc.VerifyBearerToken
	}
	if !jwtOnly {
		authOpts.Revoked = func(ctx context.Context, cookie string) (bool, error) {
			if s.store == nil {
				return false, nil
			}
			return s.store.SessionRevoked(ctx, cookie)
		}
	}
	r.Use(auth.AuthMiddlewareWithOptions(authOpts))

	s.mountUI(r)

	r.Get("/health", s.handleHealth)
	r.Get("/ready", s.handleReady)
	r.Get("/metrics", s.handleMetrics)

	r.Route("/auth", func(r chi.Router) {
		r.Get("/oidc-config", s.handleOIDCConfig)
		r.Get("/login", s.handleAuthLogin)
		r.Get("/callback", s.handleAuthCallback)
		r.Post("/callback", s.handleAuthCallback)
		r.Post("/device/start", s.handleDeviceStart)
		r.Post("/device/token", s.handleDeviceToken)
		r.With(auth.RequireAuth, auth.RequireCSRF).Post("/logout", s.handleLogout)
		r.Get("/session", s.handleSession)
	})

	r.Route("/hosts", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Get("/", s.handleListHosts)
		r.With(s.requireAdmin, auth.RequireCSRF).Post("/", s.handleCreateHost)
		r.Get("/{id}", s.handleGetHost)
		r.With(s.requireAdmin, auth.RequireCSRF).Put("/{id}", s.handleUpdateHost)
		r.With(s.requireAdmin, auth.RequireCSRF).Delete("/{id}", s.handleDeleteHost)
	})

	r.Route("/policies", func(r chi.Router) {
		r.Use(auth.RequireAuth, s.requireAdmin, s.requireBuiltinPolicies)
		r.Get("/", s.handleListPolicies)
		r.With(auth.RequireCSRF).Post("/", s.handleCreatePolicy)
		r.With(auth.RequireCSRF).Put("/{id}", s.handleUpdatePolicy)
		r.With(auth.RequireCSRF).Delete("/{id}", s.handleDeletePolicy)
	})

	r.Route("/access", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.With(auth.RequireCSRF).Post("/ssh", s.handleIssueSSHCommand)
		r.Get("/ssh-config", s.handleSSHConfig)
		r.With(auth.RequireCSRF).Post("/relay-grants", s.handleIssueRelayGrant)
		r.Get("/discovery/{host}", s.handleGetEndpointDiscovery)
		r.Get("/grants/{id}/key-status", s.handleKeyStatus)
		r.Get("/grants", s.handleListAccessGrants)
		r.Get("/requests", s.handleListAccessRequests)
	})

	r.Route("/ssh-keys", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Get("/", s.handleListSSHKeys)
		r.With(auth.RequireCSRF).Post("/", s.handleCreateSSHKey)
		r.With(auth.RequireCSRF).Delete("/{id}", s.handleDeleteSSHKey)
	})

	r.Route("/manufacturing", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(auth.RequireAuth, s.requireAdmin)
			r.Get("/tokens", s.handleListManufacturingTokens)
			r.With(auth.RequireCSRF).Post("/tokens", s.handleCreateManufacturingToken)
			r.Get("/batches", s.handleListManufacturingBatches)
			r.With(auth.RequireCSRF).Post("/batches", s.handleCreateManufacturingBatch)
			r.With(auth.RequireCSRF).Post("/batches/{id}/close", s.handleCloseManufacturingBatch)
		})
		r.Post("/enroll", s.handleEnrollDevice)
	})

	r.Route("/devices", func(r chi.Router) {
		r.Use(auth.RequireAuth, s.requireAdmin)
		r.Get("/", s.handleListDevices)
		r.With(auth.RequireCSRF).Delete("/{id}", s.handleDeleteDevice)
	})

	r.With(auth.RequireAuth, s.requireAdmin).Get("/audit", s.handleListAuditEvents)
	r.With(auth.RequireAuth).Get("/events", s.handleEvents)

	r.Route("/agents", func(r chi.Router) {
		r.Post("/heartbeat", s.handleHeartbeat)
		// Publishing a snapshot advances durable state, even on the long-poll path.
		r.Post("/authorized-keys", s.handleAgentAuthorizedKeys)
		r.Post("/authorized-keys/ack", s.handleAgentAuthorizedKeysAck)
	})

	return r
}

func (s *Server) RelayRouter() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(middleware.RequestID)
	r.Post("/internal/iroh-relay/access", s.handleRelayAccess)
	return r
}

func allowedOrigins() []string {
	if origin := strings.TrimSpace(os.Getenv("TERNAL_CORS_ORIGIN")); origin != "" {
		return []string{strings.TrimSuffix(origin, "/")}
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ready(r.Context()); err != nil {
		s.logReadinessFailure(err)
		writeError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	s.logReadinessRecovered()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) logReadinessFailure(err error) {
	msg := err.Error()
	s.readyLogMu.Lock()
	shouldLog := msg != s.lastReadyErr || time.Since(s.lastReadyLog) >= 30*time.Second
	if shouldLog {
		s.lastReadyErr = msg
		s.lastReadyLog = time.Now()
	}
	s.readyLogMu.Unlock()
	if shouldLog {
		log.Printf("readiness check failed: %s", msg)
	}
}

func (s *Server) logReadinessRecovered() {
	s.readyLogMu.Lock()
	wasFailing := s.lastReadyErr != ""
	s.lastReadyErr = ""
	s.lastReadyLog = time.Time{}
	s.readyLogMu.Unlock()
	if wasFailing {
		log.Printf("readiness check recovered")
	}
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	drops := s.store.EphemeralDrops()
	_, _ = fmt.Fprintf(w,
		"# HELP ternal_up Whether the Ternal API process is serving requests.\n# TYPE ternal_up gauge\nternal_up 1\n"+
			"# HELP ternal_rhiza_ephemeral_drops Total Rhiza ephemeral pub/sub messages dropped due to full subscriber buffers.\n# TYPE ternal_rhiza_ephemeral_drops counter\nternal_rhiza_ephemeral_drops %d\n",
		drops,
	)
	if stats, ok := s.store.ObjectStoreStats(); ok {
		_, _ = fmt.Fprintf(w,
			"# HELP ternal_rhiza_object_store_uploads_total Total Rhiza object-store upload attempts.\n# TYPE ternal_rhiza_object_store_uploads_total counter\nternal_rhiza_object_store_uploads_total %d\n"+
				"# HELP ternal_rhiza_object_store_failures_total Total Rhiza object-store operation failures.\n# TYPE ternal_rhiza_object_store_failures_total counter\nternal_rhiza_object_store_failures_total %d\n"+
				"# HELP ternal_rhiza_object_store_condition_conflicts_total Total Rhiza object-store conditional-write conflicts.\n# TYPE ternal_rhiza_object_store_condition_conflicts_total counter\nternal_rhiza_object_store_condition_conflicts_total %d\n"+
				"# HELP ternal_rhiza_object_store_dedup_hits_total Total Rhiza object-store deduplicated upload hits.\n# TYPE ternal_rhiza_object_store_dedup_hits_total counter\nternal_rhiza_object_store_dedup_hits_total %d\n"+
				"# HELP ternal_rhiza_object_store_sdk_retries_total Total Rhiza object-store SDK retries.\n# TYPE ternal_rhiza_object_store_sdk_retries_total counter\nternal_rhiza_object_store_sdk_retries_total %d\n"+
				"# HELP ternal_rhiza_object_store_bytes_uploaded_total Total bytes uploaded to Rhiza object storage.\n# TYPE ternal_rhiza_object_store_bytes_uploaded_total counter\nternal_rhiza_object_store_bytes_uploaded_total %d\n"+
				"# HELP ternal_rhiza_object_store_bytes_downloaded_total Total bytes downloaded from Rhiza object storage.\n# TYPE ternal_rhiza_object_store_bytes_downloaded_total counter\nternal_rhiza_object_store_bytes_downloaded_total %d\n",
			stats.Uploads, stats.Failures, stats.ConditionConflicts, stats.DedupHits, stats.SDKRetries, stats.BytesUploaded, stats.BytesDownloaded,
		)
	}
}

func (s *Server) isAdmin(r *http.Request) (bool, error) {
	return s.authz.IsAdmin(r.Context(), auth.GetAuth(r))
}

func (s *Server) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.GetAuth(r) == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		admin, err := s.isAdmin(r)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "authorization engine unavailable")
			return
		}
		if !admin {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireBuiltinPolicies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.authz.Mode() == authz.ModeExternal {
			writeError(w, http.StatusNotImplemented, "policies are managed by external authorizer")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleOIDCConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"issuer":       s.auth.Issuer,
		"client_id":    s.auth.ClientID,
		"redirect_url": s.auth.RedirectURL,
		"admin_group":  s.auth.AdminGroup,
		"groups_claim": s.auth.GroupsClaim,
		"dev_headers":  s.devHeaders,
		"auth_mode":    s.auth.EffectiveMode(),
		"authz_mode":   s.authz.Mode(),
		"ui_enabled":   s.uiEnabled,
	})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if s.auth.EffectiveMode() == auth.AuthModeJWT {
		writeError(w, http.StatusNotImplemented, "session login is disabled in jwt auth mode")
		return
	}
	if s.oidcErr != nil {
		writeError(w, http.StatusServiceUnavailable, "OIDC is not configured")
		return
	}
	authorizationURL, signedState, err := s.oidc.BeginLogin(r.Context(), s.sessionKey)
	if err != nil {
		writeError(w, http.StatusBadGateway, "OIDC provider unavailable")
		return
	}
	auth.SetOIDCStateCookie(w, signedState, s.auth.SecureCookies())
	http.Redirect(w, r, authorizationURL, http.StatusFound)
}

// Providers redirect by GET, which Rhiza may replay during a handoff. Only
// the same-origin POST may consume a code. The GET response never interpolates
// credentials, and the POST keeps the signed SameSite=Lax state cookie.
const callbackScript = `const params = new URLSearchParams(location.search);
history.replaceState(null, "", "/auth/callback");
const form = document.forms[0];
form.elements.code.value = params.get("code");
form.elements.state.value = params.get("state");
form.submit();`

func (s *Server) handleAuthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.auth.EffectiveMode() == auth.AuthModeJWT {
		writeError(w, http.StatusNotImplemented, "session login is disabled in jwt auth mode")
		return
	}
	if s.oidcErr != nil {
		writeError(w, http.StatusServiceUnavailable, "OIDC is not configured")
		return
	}
	var params url.Values
	var parseErr error
	if r.Method == http.MethodGet {
		params, parseErr = url.ParseQuery(r.URL.RawQuery)
	} else {
		parseErr = r.ParseForm()
		params = r.PostForm
	}
	code, state := params.Get("code"), params.Get("state")
	stateCookie, err := r.Cookie(auth.OIDCStateCookie)
	if parseErr != nil || (r.Method == http.MethodPost && r.URL.RawQuery != "") ||
		code == "" || state == "" || len(params["code"]) != 1 || len(params["state"]) != 1 || params.Has("error") || err != nil {
		writeError(w, http.StatusBadRequest, "invalid OIDC callback")
		return
	}
	if r.Method == http.MethodGet {
		hash := sha256.Sum256([]byte(callbackScript))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'sha256-"+base64.StdEncoding.EncodeToString(hash[:])+"'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		_, _ = w.Write([]byte(`<!doctype html><title>Signing in</title>
<form method="post" action="/auth/callback"><input type="hidden" name="code"><input type="hidden" name="state"></form>
<noscript>Enable JavaScript to complete sign-in.</noscript><script>` + callbackScript + `</script>`))
		return
	}
	claims, err := s.oidc.CompleteLogin(r.Context(), code, state, stateCookie.Value, s.sessionKey)
	auth.ClearOIDCStateCookie(w, s.auth.SecureCookies())
	if err != nil {
		writeError(w, http.StatusUnauthorized, "OIDC login failed")
		return
	}
	if _, _, err := s.issueSession(w, *claims, time.Now().Add(s.sessionTTL)); err != nil {
		writeError(w, http.StatusInternalServerError, "session creation failed")
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleDeviceStart(w http.ResponseWriter, r *http.Request) {
	if s.auth.EffectiveMode() == auth.AuthModeJWT {
		writeError(w, http.StatusNotImplemented, "session login is disabled in jwt auth mode")
		return
	}
	if s.oidcErr != nil {
		writeError(w, http.StatusServiceUnavailable, "OIDC is not configured")
		return
	}
	device, err := s.oidc.StartDevice(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "device authorization unavailable")
		return
	}
	writeJSON(w, http.StatusOK, device)
}

func (s *Server) handleDeviceToken(w http.ResponseWriter, r *http.Request) {
	if s.auth.EffectiveMode() == auth.AuthModeJWT {
		writeError(w, http.StatusNotImplemented, "session login is disabled in jwt auth mode")
		return
	}
	if s.oidcErr != nil {
		writeError(w, http.StatusServiceUnavailable, "OIDC is not configured")
		return
	}
	var request struct {
		DeviceCode string `json:"device_code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid device token request")
		return
	}
	claims, providerExpiry, err := s.oidc.PollDevice(r.Context(), request.DeviceCode)
	if err != nil {
		if providerErr, ok := err.(*auth.ProviderError); ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": providerErr.Code})
			return
		}
		writeError(w, http.StatusBadGateway, "device token exchange failed")
		return
	}
	expiry := time.Now().Add(s.sessionTTL)
	if !providerExpiry.IsZero() && providerExpiry.Before(expiry) {
		expiry = providerExpiry
	}
	signed, csrf, err := s.issueSession(nil, *claims, expiry)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session creation failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"session_cookie": signed, "csrf_token": csrf, "expires_at": expiry.Unix()})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth.EffectiveMode() == auth.AuthModeJWT {
		writeError(w, http.StatusNotImplemented, "session logout is disabled in jwt auth mode")
		return
	}
	cookie, err := r.Cookie(auth.SessionCookie)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	session, err := auth.VerifySession(cookie.Value, s.sessionKey)
	if err != nil || s.store == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err := s.store.RevokeSession(r.Context(), cookie.Value, session.ExpiresAt); err != nil {
		writeError(w, http.StatusInternalServerError, "session revocation failed")
		return
	}
	auth.ClearSessionCookie(w, s.auth.SecureCookies())
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) issueSession(w http.ResponseWriter, claims auth.UserClaims, expiry time.Time) (string, string, error) {
	csrfToken, err := auth.NewRandomToken(32)
	if err != nil {
		return "", "", err
	}
	signed, err := auth.SignSession(auth.SessionData{User: claims, CSRFToken: csrfToken, ExpiresAt: expiry.Unix()}, s.sessionKey)
	if err != nil {
		return "", "", err
	}
	if w != nil {
		ttl := int(time.Until(expiry).Seconds())
		if ttl < 1 {
			return "", "", fmt.Errorf("session expiry is not in the future")
		}
		auth.SetSessionCookie(w, signed, ttl, s.auth.SecureCookies())
	}
	return signed, csrfToken, nil
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	a := auth.GetAuth(r)
	if a == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{"authenticated": false})
		return
	}
	admin, err := s.isAdmin(r)
	if err != nil {
		admin = false
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"authenticated": true,
		"user":          a.User,
		"is_admin":      admin,
		"csrf_token":    a.CSRFToken,
	})
}

func (s *Server) handleListHosts(w http.ResponseWriter, r *http.Request) {
	hosts, err := s.store.ListHosts(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	visible, err := s.authz.FilterVisibleHosts(r.Context(), auth.GetAuth(r), hosts)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, publicHosts(visible))
}

type publicHost struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	SSHUser  string            `json:"ssh_user"`
	Tags     map[string]string `json:"tags"`
	SSHPort  uint16            `json:"ssh_port"`
	Status   string            `json:"status"`
	Owner    string            `json:"owner"`
	LastSeen *int64            `json:"last_seen,omitempty"`
}

func publicHosts(hosts []core.Host) []publicHost {
	result := make([]publicHost, 0, len(hosts))
	for _, host := range hosts {
		result = append(result, publicHost{
			ID: host.ID, Name: host.Name, SSHUser: host.SSHUser, Tags: host.Tags,
			SSHPort: host.SSHPort, Status: host.Status, Owner: host.Owner, LastSeen: host.LastSeen,
		})
	}
	return result
}

func (s *Server) handleCreateHost(w http.ResponseWriter, r *http.Request) {
	var h store.NewHost
	if err := json.NewDecoder(r.Body).Decode(&h); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	created, err := s.store.CreateHost(r.Context(), h, auth.GetAuth(r).User.PrincipalID())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleGetHost(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	host, err := s.store.GetHost(r.Context(), id)
	if err != nil {
		writeReadError(w, err)
		return
	}
	if host == nil {
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	allowed, err := s.authz.AllowHostSSH(r.Context(), auth.GetAuth(r), authz.ActionHostRead, host, host.SSHUser)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if !allowed {
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	writeJSON(w, http.StatusOK, host)
}

func (s *Server) handleUpdateHost(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var h store.NewHost
	if err := json.NewDecoder(r.Body).Decode(&h); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if err := s.store.UpdateHost(r.Context(), id, h, auth.GetAuth(r).User.PrincipalID()); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDeleteHost(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.store.DeleteHost(r.Context(), id, auth.GetAuth(r).User.PrincipalID()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleListPolicies(w http.ResponseWriter, r *http.Request) {
	policies, err := s.store.ListPolicies(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, policies)
}

func validatePolicyRequest(p store.NewPolicy) error {
	for _, u := range p.SSHUsers {
		if !core.ValidSSHUser(u) {
			return fmt.Errorf("invalid ssh user %q", u)
		}
	}
	return nil
}

func (s *Server) handleCreatePolicy(w http.ResponseWriter, r *http.Request) {
	var p store.NewPolicy
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if err := validatePolicyRequest(p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.store.CreatePolicy(r.Context(), p, auth.GetAuth(r).User.PrincipalID())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var p store.NewPolicy
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if err := validatePolicyRequest(p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.UpdatePolicy(r.Context(), id, p, auth.GetAuth(r).User.PrincipalID()); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDeletePolicy(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.store.DeletePolicy(r.Context(), id, auth.GetAuth(r).User.PrincipalID()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleIssueSSHCommand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID  string `json:"host_id"`
		SSHUser string `json:"ssh_user"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	host, err := s.store.GetHost(r.Context(), req.HostID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if host == nil {
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	identity := auth.GetAuth(r)
	if req.SSHUser == "" {
		req.SSHUser = host.SSHUser
	}
	allowed, err := s.authz.AllowHostSSH(r.Context(), identity, authz.ActionAccessSSH, host, req.SSHUser)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if !allowed {
		if err := s.store.RecordPolicyDenied(r.Context(), "access.ssh.denied", host.ID, identity.User.PrincipalID()); err != nil {
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	device, err := s.store.GetDeviceByHostID(r.Context(), host.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if device == nil {
		writeError(w, http.StatusConflict, "host has no enrolled device")
		return
	}
	if device.State == "revoked" {
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	if !core.ValidHostKeyFingerprint(device.SSHHostKeyFingerprint) {
		writeError(w, http.StatusConflict, "host has no verified SSH host-key fingerprint")
		return
	}
	discovery, err := s.store.GetEndpointDiscovery(r.Context(), host.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if discovery == nil {
		writeError(w, http.StatusConflict, "host has no explicit relay or direct route")
		return
	}
	cmd, err := core.BuildStrictGrantAwareSSHCommand(
		"ternalctl", host.ID, host.EndpointID, req.SSHUser, host.SSHPort,
		device.SSHHostKeyFingerprint,
		&core.RelayConfig{RelayURLs: discovery.RelayURLs}, discovery.DirectAddresses,
	)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	principalID := identity.User.PrincipalID()
	keys, err := s.store.ListSSHKeys(r.Context(), principalID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if len(keys) == 0 {
		writeError(w, http.StatusConflict, "register an SSH public key before requesting access")
		return
	}
	grantID, err := s.store.IssueSSHAccess(r.Context(), principalID, host.ID, req.SSHUser, time.Now().Add(5*time.Minute).Unix())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not issue access grant")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"program": cmd.Program, "args": cmd.Args, "grant_id": grantID,
	})
}

func (s *Server) handleSSHConfig(w http.ResponseWriter, r *http.Request) {
	a := auth.GetAuth(r)
	if a == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	hosts, err := s.store.ListHosts(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	visible, err := s.authz.FilterVisibleHosts(r.Context(), a, hosts)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var configs []string
	for _, h := range visible {
		device, deviceErr := s.store.GetDeviceByHostID(r.Context(), h.ID)
		discovery, discoveryErr := s.store.GetEndpointDiscovery(r.Context(), h.ID)
		if deviceErr != nil || discoveryErr != nil || device == nil || device.State == "revoked" || discovery == nil {
			continue
		}
		cmd, err := core.BuildStrictGrantAwareSSHCommand("ternalctl", h.ID, h.EndpointID, h.SSHUser, h.SSHPort, device.SSHHostKeyFingerprint, &core.RelayConfig{RelayURLs: discovery.RelayURLs}, discovery.DirectAddresses)
		if err != nil {
			continue
		}
		options := make([]string, 0)
		for i := 0; i+1 < len(cmd.Args); i++ {
			if cmd.Args[i] == "-o" {
				options = append(options, "  "+strings.Replace(cmd.Args[i+1], "=", " ", 1))
			}
		}
		entry, ok := sshConfigEntry(h.Name, h.EndpointID, h.SSHPort, h.SSHUser, options)
		if !ok {
			continue
		}
		configs = append(configs, entry)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"configs": configs})
}

// sshConfigEntry renders one SSH config block. It reports false for host
// names outside the strict alias grammar so legacy rows can never inject
// additional directives; writers reject such names at enrollment time.
func sshConfigEntry(name, endpointID string, sshPort uint16, sshUser string, options []string) (string, bool) {
	if !core.ValidHostName(name) || !core.ValidSSHUser(sshUser) {
		return "", false
	}
	return fmt.Sprintf("Host %s\n  HostName %s\n  Port %d\n  User %s\n%s",
		name, endpointID, sshPort, sshUser, strings.Join(options, "\n")), true
}

func (s *Server) handleIssueRelayGrant(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID           string `json:"host_id"`
		ClientEndpointID string `json:"client_endpoint_id"`
		SSHUser          string `json:"ssh_user"`
		TTL              int64  `json:"ttl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.TTL != 0 && req.TTL != 300 {
		writeError(w, http.StatusBadRequest, "relay grants are fixed at 300 seconds")
		return
	}
	if len(req.ClientEndpointID) != 64 || !isHex(req.ClientEndpointID) {
		writeError(w, http.StatusBadRequest, "invalid client endpoint id")
		return
	}
	identity := auth.GetAuth(r)
	host, err := s.store.GetHost(r.Context(), req.HostID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if host == nil {
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	account := req.SSHUser
	if account == "" {
		account = host.SSHUser
	}
	allowed, err := s.authz.AllowHostSSH(r.Context(), identity, authz.ActionRelay, host, account)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if !allowed {
		if err := s.store.RecordPolicyDenied(r.Context(), "relay.grant.denied", host.ID, identity.User.PrincipalID()); err != nil {
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	device, err := s.store.GetDeviceByHostID(r.Context(), host.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if device == nil {
		writeError(w, http.StatusConflict, "host has no enrolled device")
		return
	}
	if device.State == "revoked" {
		writeError(w, http.StatusNotFound, "host not found")
		return
	}
	grant, err := s.store.CreateRelayAccessGrant(r.Context(), req.HostID, strings.ToLower(req.ClientEndpointID), identity.User.PrincipalID(), 300)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, grant)
}

func (s *Server) handleGetEndpointDiscovery(w http.ResponseWriter, r *http.Request) {
	hostID := chi.URLParam(r, "host")
	host, err := s.store.GetHost(r.Context(), hostID)
	if err != nil {
		writeReadError(w, err)
		return
	}
	if host == nil || !s.canAccessHost(r, host, host.SSHUser) {
		writeError(w, http.StatusNotFound, "discovery not found")
		return
	}
	device, err := s.store.GetDeviceByHostID(r.Context(), host.ID)
	if err != nil {
		writeReadError(w, err)
		return
	}
	if device == nil || device.State == "revoked" {
		writeError(w, http.StatusNotFound, "discovery not found")
		return
	}
	discovery, err := s.store.GetEndpointDiscovery(r.Context(), host.ID)
	if err != nil {
		writeReadError(w, err)
		return
	}
	if discovery == nil {
		writeError(w, http.StatusNotFound, "discovery not found")
		return
	}
	writeJSON(w, http.StatusOK, discovery)
}

func (s *Server) handleKeyStatus(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	grant, err := s.store.GetAccessGrant(r.Context(), id)
	if err != nil {
		writeReadError(w, err)
		return
	}
	if grant == nil {
		writeError(w, http.StatusNotFound, "grant not found")
		return
	}
	identity := auth.GetAuth(r)
	admin, err := s.isAdmin(r)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "authorization engine unavailable")
		return
	}
	if !admin && grant.UserID != identity.User.PrincipalID() {
		writeError(w, http.StatusNotFound, "grant not found")
		return
	}
	if !grant.KeyInstalled && r.URL.Query().Get("wait") == "1" {
		if ch, cancel, err := s.store.WatchTables("authorized_keys_snapshots", "authorized_keys_snapshot_grants", "access_grants"); err == nil {
			defer cancel()
			timer := time.NewTimer(25 * time.Second)
			defer timer.Stop()
			for !grant.KeyInstalled {
				select {
				case <-r.Context().Done():
					return
				case <-timer.C:
					goto respond
				case _, ok := <-ch:
					if !ok {
						goto respond
					}
					updated, err := s.store.GetAccessGrant(r.Context(), id)
					if err != nil || updated == nil {
						goto respond
					}
					grant = updated
				}
			}
		}
	}
respond:
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"installed": grant.KeyInstalled,
	})
}

func tablesForView(view string) ([]string, bool) {
	switch view {
	case "", "hosts":
		return []string{"hosts", "devices"}, false
	case "keys":
		return []string{"ssh_keys"}, false
	case "policies":
		return []string{"policies"}, true
	case "access":
		return []string{"access_grants", "access_requests"}, false
	case "audit":
		return []string{"audit_events"}, true
	default:
		return nil, false
	}
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	view := r.URL.Query().Get("view")
	if view == "" {
		view = "hosts"
	}
	tables, adminOnly := tablesForView(view)
	if len(tables) == 0 {
		writeError(w, http.StatusBadRequest, "unknown event view")
		return
	}
	if adminOnly {
		admin, err := s.isAdmin(r)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "authorization engine unavailable")
			return
		}
		if !admin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
	}
	if _, ok := w.(http.Flusher); !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	watchCh, cancelWatch, err := s.store.WatchTables(tables...)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "event stream unavailable")
		return
	}
	defer cancelWatch()

	var presenceCh <-chan []byte
	if view == "hosts" {
		if ch, cancelPresence, err := s.store.EphemeralSubscribe("presence:hosts"); err == nil {
			defer cancelPresence()
			presenceCh = ch
		}
	}

	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	guarded := os.Getenv("TERNAL_GUARD_SERVICE") != ""
	current := func() bool {
		if !guarded {
			return true
		}
		// A local table watch can survive sealing. Ready uses a linearizable
		// SQL read, unlike the SDK's intentionally local drain health endpoint.
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		return s.store.Ready(ctx) == nil
	}
	streamEvents(w, r.Context(), view, watchCh, presenceCh, keepalive.C, current)
}

func streamEvents(w http.ResponseWriter, ctx context.Context, view string, watchCh <-chan uint64, presenceCh <-chan []byte, keepalive <-chan time.Time, current func() bool) {
	if !current() {
		writeError(w, http.StatusServiceUnavailable, "event stream unavailable")
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	send := func(format string, args ...any) bool {
		_, err := fmt.Fprintf(w, format, args...)
		return err == nil && rc.Flush() == nil
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if !send("event: ready\ndata: {\"view\":%q}\n\n", view) {
		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case tip, open := <-watchCh:
			if !open {
				return
			}
			if !send("event: update\ndata: {\"tip\":%d,\"view\":%q}\n\n", tip, view) {
				return
			}
		case payload, open := <-presenceCh:
			if !open {
				presenceCh = nil
				continue
			}
			if !send("event: presence\ndata: %s\n\n", string(payload)) {
				return
			}
		case <-keepalive:
			// End stale streams so EventSource reconnects and refreshes on ready.
			if !current() || !send(": keepalive\n\n") {
				return
			}
		}
	}
}

func (s *Server) handleListAccessGrants(w http.ResponseWriter, r *http.Request) {
	identity := auth.GetAuth(r)
	admin, err := s.isAdmin(r)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "authorization engine unavailable")
		return
	}
	var grants []store.AccessGrant
	if admin {
		grants, err = s.store.ListAccessGrants(r.Context())
	} else {
		grants, err = s.store.ListUserAccessGrants(r.Context(), identity.User.PrincipalID())
	}
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, grants)
}

func (s *Server) handleListAccessRequests(w http.ResponseWriter, r *http.Request) {
	identity := auth.GetAuth(r)
	admin, err := s.isAdmin(r)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "authorization engine unavailable")
		return
	}
	var requests []store.AccessRequest
	if admin {
		requests, err = s.store.ListAccessRequests(r.Context())
	} else {
		requests, err = s.store.ListUserAccessRequests(r.Context(), identity.User.PrincipalID())
	}
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, requests)
}

func (s *Server) canAccessHost(r *http.Request, host *core.Host, sshUser string) bool {
	allowed, err := s.authz.AllowHostSSH(r.Context(), auth.GetAuth(r), authz.ActionDiscovery, host, sshUser)
	return err == nil && allowed
}

func (s *Server) handleListSSHKeys(w http.ResponseWriter, r *http.Request) {
	a := auth.GetAuth(r)
	if a == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	keys, err := s.store.ListSSHKeys(r.Context(), a.User.PrincipalID())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, keys)
}

func (s *Server) handleCreateSSHKey(w http.ResponseWriter, r *http.Request) {
	a := auth.GetAuth(r)
	if a == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req struct {
		PublicKey string `json:"public_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	parsed, comment, _, rest, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(req.PublicKey)))
	if err != nil || len(strings.TrimSpace(string(rest))) != 0 {
		writeError(w, http.StatusBadRequest, "invalid SSH public key")
		return
	}
	canonical := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(parsed)))
	if strings.TrimSpace(comment) != "" {
		canonical += " " + strings.TrimSpace(comment)
	}
	key, err := s.store.CreateSSHKey(r.Context(), a.User.PrincipalID(), canonical, ssh.FingerprintSHA256(parsed))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, key)
}

func (s *Server) handleDeleteSSHKey(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	identity := auth.GetAuth(r)
	admin, err := s.isAdmin(r)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "authorization engine unavailable")
		return
	}
	deleted, err := s.store.DeleteSSHKeyForUser(r.Context(), id, identity.User.PrincipalID(), admin)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "SSH key not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleListManufacturingTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.store.ListManufacturingTokens(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tokens)
}

func (s *Server) handleCreateManufacturingToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BatchID   string `json:"batch_id"`
		ExpiresAt *int64 `json:"expires_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	token, err := s.store.CreateManufacturingToken(r.Context(), req.BatchID, req.ExpiresAt, auth.GetAuth(r).User.PrincipalID())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, token)
}

func (s *Server) handleListManufacturingBatches(w http.ResponseWriter, r *http.Request) {
	batches, err := s.store.ListManufacturingBatches(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, batches)
}

func (s *Server) handleCreateManufacturingBatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name         string `json:"name"`
		SerialPrefix string `json:"serial_prefix"`
		ExpiresAt    int64  `json:"expires_at"`
		MaxDevices   int64  `json:"max_devices"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	batch, token, err := s.store.CreateManufacturingBatch(r.Context(), req.Name, req.SerialPrefix, req.ExpiresAt, req.MaxDevices, auth.GetAuth(r).User.PrincipalID())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]interface{}{"item": batch, "token": token})
}

func (s *Server) handleCloseManufacturingBatch(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.store.CloseManufacturingBatch(r.Context(), id, auth.GetAuth(r).User.PrincipalID()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleEnrollDevice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token           string            `json:"token"`
		EndpointID      string            `json:"endpoint_id"`
		SerialNumber    string            `json:"serial"`
		Model           string            `json:"model"`
		Fingerprint     string            `json:"ssh_host_key_fingerprint"`
		DevicePublicKey string            `json:"device_public_key"`
		SSHUser         string            `json:"ssh_user"`
		SSHPort         uint16            `json:"ssh_port"`
		Tags            map[string]string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	publicKey, decodeErr := base64.StdEncoding.DecodeString(req.DevicePublicKey)
	if len(req.EndpointID) != 64 || !isHex(req.EndpointID) || !core.ValidHostKeyFingerprint(req.Fingerprint) || decodeErr != nil || len(publicKey) != ed25519.PublicKeySize {
		writeError(w, http.StatusBadRequest, "invalid enrollment request")
		return
	}
	device, err := s.store.EnrollDevice(r.Context(), req.Token, strings.ToLower(req.EndpointID), req.SerialNumber, req.Model, req.Fingerprint, req.DevicePublicKey, req.SSHUser, req.SSHPort, req.Tags)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, device)
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.store.ListDevices(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, devices)
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.store.DeleteDevice(r.Context(), id, auth.GetAuth(r).User.PrincipalID()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Status      string                `json:"service_status"`
		Serial      string                `json:"serial"`
		EndpointID  string                `json:"endpoint_id"`
		Fingerprint string                `json:"ssh_host_key_fingerprint"`
		Timestamp   int64                 `json:"timestamp"`
		Signature   string                `json:"signature"`
		Discovery   *deviceauth.Discovery `json:"discovery"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	device, err := s.verifyDevice(r, req.Serial, req.EndpointID, req.Fingerprint, req.Timestamp, req.Signature,
		deviceauth.HeartbeatPayload(req.Serial, req.EndpointID, req.Fingerprint, req.Timestamp, req.Status, req.Discovery))
	if err != nil {
		writeDeviceVerificationError(w, err)
		return
	}
	var direct, relays []string
	if req.Discovery != nil {
		direct, relays = req.Discovery.DirectAddresses, req.Discovery.RelayURLs
	}
	if err := s.store.TouchDevice(r.Context(), device.ID, device.HostID, req.EndpointID, req.Fingerprint, req.Status, direct, relays); err != nil {
		writeError(w, http.StatusServiceUnavailable, "device state unavailable")
		return
	}
	if req.Status == "healthy" {
		if _, err := s.store.RenewRelayAccessGrant(r.Context(), device.HostID, strings.ToLower(req.EndpointID), "device:"+device.SerialNumber, 300); err != nil {
			writeError(w, http.StatusInternalServerError, "could not renew device relay admission")
			return
		}
	}
	if presence, err := json.Marshal(map[string]any{
		"host_id": device.HostID,
		"status":  req.Status,
		"ts":      time.Now().Unix(),
	}); err == nil {
		_ = s.store.EphemeralPublish(r.Context(), "presence:hosts", presence)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleAgentAuthorizedKeys(w http.ResponseWriter, r *http.Request) {
	sshUser := r.URL.Query().Get("ssh_user")
	serial := r.Header.Get("X-Ternal-Device-Serial")
	endpointID := r.Header.Get("X-Ternal-Device-Endpoint-Id")
	fingerprint := r.Header.Get("X-Ternal-Device-Ssh-Host-Key-Fingerprint")
	timestamp, err := parseTimestamp(r.Header.Get("X-Ternal-Device-Timestamp"))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "device authentication failed")
		return
	}
	signature := r.Header.Get("X-Ternal-Device-Signature")
	device, err := s.verifyDevice(r, serial, endpointID, fingerprint, timestamp, signature, deviceauth.AuthorizedKeysPayload(serial, endpointID, fingerprint, timestamp, sshUser))
	if err != nil {
		writeDeviceVerificationError(w, err)
		return
	}
	body, digestHex, generation, err := s.store.PublishAuthorizedKeysSnapshot(r.Context(), device.HostID, sshUser)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if r.URL.Query().Get("wait") == "1" {
		if afterGen, parseErr := strconv.ParseInt(r.URL.Query().Get("after_generation"), 10, 64); parseErr == nil && afterGen >= 0 && generation == afterGen {
			if ch, cancel, watchErr := s.store.WatchTables("access_grants", "ssh_keys", "devices", "hosts"); watchErr == nil {
				defer cancel()
				// A pending publish blocks write drain; finish before the agent's 15s timeout.
				timer := time.NewTimer(10 * time.Second)
				defer timer.Stop()
				for generation == afterGen {
					select {
					case <-r.Context().Done():
						return
					case <-timer.C:
						goto sendSnapshot
					case _, ok := <-ch:
						if !ok {
							goto sendSnapshot
						}
						nextBody, nextDigest, nextGen, pubErr := s.store.PublishAuthorizedKeysSnapshot(r.Context(), device.HostID, sshUser)
						if pubErr != nil {
							goto sendSnapshot
						}
						body, digestHex, generation = nextBody, nextDigest, nextGen
					}
				}
			}
		}
	}
sendSnapshot:
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Ternal-Authorized-Keys-Generation", fmt.Sprint(generation))
	w.Header().Set("X-Ternal-Authorized-Keys-Sha256", digestHex)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

func (s *Server) handleAgentAuthorizedKeysAck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SSHUser    string `json:"ssh_user"`
		Generation int64  `json:"generation"`
		SHA256     string `json:"sha256"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid acknowledgement")
		return
	}
	serial := r.Header.Get("X-Ternal-Device-Serial")
	endpointID := r.Header.Get("X-Ternal-Device-Endpoint-Id")
	fingerprint := r.Header.Get("X-Ternal-Device-Ssh-Host-Key-Fingerprint")
	timestamp, err := parseTimestamp(r.Header.Get("X-Ternal-Device-Timestamp"))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "device authentication failed")
		return
	}
	signature := r.Header.Get("X-Ternal-Device-Signature")
	payload := deviceauth.AuthorizedKeysAckPayload(serial, endpointID, fingerprint, timestamp, req.SSHUser, req.Generation, req.SHA256)
	device, err := s.verifyDevice(r, serial, endpointID, fingerprint, timestamp, signature, payload)
	if err != nil {
		writeDeviceVerificationError(w, err)
		return
	}
	if err := s.store.AcknowledgeAuthorizedKeys(r.Context(), device.HostID, req.SSHUser, req.Generation, req.SHA256); err != nil {
		writeError(w, http.StatusConflict, "authorized_keys acknowledgement rejected")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeDeviceVerificationError(w http.ResponseWriter, err error) {
	if errors.Is(err, errDeviceStoreUnavailable) {
		writeError(w, http.StatusServiceUnavailable, "device state unavailable")
		return
	}
	writeError(w, http.StatusUnauthorized, "device authentication failed")
}

func (s *Server) verifyDevice(r *http.Request, serial, endpointID, fingerprint string, timestamp int64, signature, payload string) (*store.Device, error) {
	if !deviceauth.Fresh(timestamp, time.Now()) {
		return nil, fmt.Errorf("stale signature")
	}
	device, err := s.store.GetDeviceBySerial(r.Context(), serial)
	if err != nil {
		return nil, errDeviceStoreUnavailable
	}
	if device == nil || device.State == "revoked" || device.EndpointID != endpointID || device.SSHHostKeyFingerprint != fingerprint {
		return nil, fmt.Errorf("device identity mismatch")
	}
	if err := deviceauth.Verify(device.DevicePublicKey, payload, signature); err != nil {
		return nil, err
	}
	return device, nil
}

func parseTimestamp(value string) (int64, error) {
	return strconv.ParseInt(value, 10, 64)
}

func (s *Server) handleRelayAccess(w http.ResponseWriter, r *http.Request) {
	if s.relayToken == "" {
		writeRelayDecision(w, http.StatusServiceUnavailable, false)
		return
	}
	authHeader := r.Header.Get("Authorization")
	token := strings.TrimPrefix(authHeader, "Bearer ")
	if token == authHeader || !relaySecretMatches(s.relayToken, token) {
		writeRelayDecision(w, http.StatusUnauthorized, false)
		return
	}
	endpointID := r.Header.Get("X-Iroh-Nodeid")
	if len(endpointID) != 64 || !isHex(endpointID) {
		writeRelayDecision(w, http.StatusBadRequest, false)
		return
	}
	endpointID = strings.ToLower(endpointID)
	allowed, err := s.store.RelayEndpointAllowed(r.Context(), endpointID)
	if err != nil {
		writeRelayDecision(w, http.StatusInternalServerError, false)
		return
	}
	if allowed {
		writeRelayDecision(w, http.StatusOK, true)
	} else {
		writeRelayDecision(w, http.StatusForbidden, false)
	}
}

func relaySecretMatches(expected, presented string) bool {
	expectedHash := sha256.Sum256([]byte(expected))
	presentedHash := sha256.Sum256([]byte(presented))
	return subtle.ConstantTimeCompare(expectedHash[:], presentedHash[:]) == 1
}

func isHex(value string) bool {
	for _, char := range value {
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return false
		}
	}
	return true
}

func writeRelayDecision(w http.ResponseWriter, status int, allowed bool) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	if allowed {
		_, _ = w.Write([]byte("true"))
	} else {
		_, _ = w.Write([]byte("false"))
	}
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	value := reflect.ValueOf(v)
	if value.IsValid() && value.Kind() == reflect.Slice && value.IsNil() {
		v = []interface{}{}
	}
	json.NewEncoder(w).Encode(v)
}

func (s *Server) handleListAuditEvents(w http.ResponseWriter, r *http.Request) {
	events, err := s.store.ListAuditEvents(r.Context(), 100)
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, events)
}

// Only use for read-only requests: during handoff the SDK may replay a 503 on Green.
func writeReadError(w http.ResponseWriter, err error) {
	if store.IsReadUnavailable(err) {
		writeError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	writeError(w, http.StatusInternalServerError, "internal server error")
}

func writeStoreError(w http.ResponseWriter, err error) {
	lower := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, store.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), store.ErrValidation.Error()+": ")
		writeError(w, http.StatusBadRequest, msg)
	case errors.Is(err, store.ErrConflict),
		strings.Contains(lower, "unique constraint"),
		strings.Contains(lower, "duplicate"):
		writeError(w, http.StatusConflict, "resource already exists")
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	if status == http.StatusInternalServerError {
		msg = "internal server error"
	}
	writeJSON(w, status, map[string]string{"error": msg})
}
