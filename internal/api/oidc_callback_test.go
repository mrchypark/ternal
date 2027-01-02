package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mrchypark/ternal/internal/auth"
)

func TestOIDCCallbackOnlyExchangesOnPost(t *testing.T) {
	var exchanges atomic.Int32
	const code = "sensitive+code"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			issuer := "http://" + r.Host
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
				"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys",
			})
		case "/token":
			exchanges.Add(1)
			if r.PostFormValue("code") != code || r.PostFormValue("code_verifier") == "" {
				t.Error("missing code or PKCE verifier")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	s := NewServer(nil)
	s.auth = auth.OIDCConfig{
		Issuer: provider.URL, ClientID: "ternal", ClientSecret: "fixture",
		RedirectURL: "https://example.invalid/auth/callback", AdminGroup: "admins", GroupsClaim: "groups",
	}
	s.oidc, s.oidcErr = auth.NewOIDCClient(s.auth)
	if s.oidcErr != nil {
		t.Fatal(s.oidcErr)
	}
	router := s.Router()
	login := httptest.NewRecorder()
	router.ServeHTTP(login, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	loc, err := login.Result().Location()
	if err != nil || login.Code != http.StatusFound || loc.Query().Get("state") == "" {
		t.Fatalf("login failed: %d", login.Code)
	}
	cookie := login.Result().Cookies()[0]
	form := url.Values{"code": {code}, "state": {loc.Query().Get("state")}}.Encode()
	callback := func(method, query, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/auth/callback"+query, strings.NewReader(body))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	for range 2 {
		w := callback(http.MethodGet, "?"+form, "")
		page := w.Body.String()
		_, script, _ := strings.Cut(page, "<script>")
		script, _, _ = strings.Cut(script, "</script>")
		hash := sha256.Sum256([]byte(script))
		if w.Code != http.StatusOK || len(w.Result().Cookies()) != 0 ||
			!strings.Contains(page, `<form method="post" action="/auth/callback">`) ||
			strings.Contains(page, code) || strings.Contains(page, loc.Query().Get("state")) ||
			w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(w.Header().Get("Content-Security-Policy"), "'sha256-"+base64.StdEncoding.EncodeToString(hash[:])+"'") {
			t.Fatal("unexpected callback landing response")
		}
	}
	for _, test := range []struct {
		query, body string
		want        int
	}{
		{"?" + form, "", http.StatusBadRequest},
		{"", form + "&code=duplicate", http.StatusBadRequest},
		{"", "state=wrong&code=fixture", http.StatusUnauthorized},
	} {
		if w := callback(http.MethodPost, test.query, test.body); w.Code != test.want {
			t.Fatalf("invalid callback status = %d, want %d", w.Code, test.want)
		}
	}
	if exchanges.Load() != 0 {
		t.Fatal("GET replay or invalid callback consumed a code")
	}
	w := callback(http.MethodPost, "", form)
	if w.Code != http.StatusUnauthorized || exchanges.Load() != 1 {
		t.Fatalf("provider rejection status %d, exchanges %d", w.Code, exchanges.Load())
	}
}
