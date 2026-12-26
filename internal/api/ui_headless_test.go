//go:build headless

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mrchypark/ternal/internal/store"
)

func TestHeadlessBuildRejectsUIEnabledAndOmitsPortal(t *testing.T) {
	t.Setenv("TERNAL_DEV_HEADERS", "1")
	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	t.Setenv("TERNAL_UI_ENABLED", "true")
	srv := NewServer(s)
	if err := srv.ValidateRuntime("127.0.0.1:3000"); err == nil || !strings.Contains(err.Error(), "headless") {
		t.Fatalf("ValidateRuntime with TERNAL_UI_ENABLED=true in headless build = %v, want headless error", err)
	}

	t.Setenv("TERNAL_UI_ENABLED", "")
	headlessSrv := NewServer(s)
	if err := headlessSrv.ValidateRuntime("127.0.0.1:3000"); err != nil {
		t.Fatalf("ValidateRuntime default in headless build failed: %v", err)
	}
	w := httptest.NewRecorder()
	headlessSrv.Router().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET / in headless build = %d, want 404", w.Code)
	}
}
