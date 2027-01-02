package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise native EventSource reconnects with the actual bundled HTMX and
// portal scripts. No event replay or writes follow the old stream's EOF.
func TestPortalReconnectRefreshesAuthenticatedView(t *testing.T) {
	var chrome string
	for _, name := range []string{"google-chrome", "chromium", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"} {
		if path, err := exec.LookPath(name); err == nil {
			chrome = path
			break
		}
	}
	if chrome == "" || os.Geteuid() == 0 {
		t.Skip("requires a non-root sandboxed Chrome or Chromium")
	}
	for _, expired := range []bool{false, true} {
		want := "fresh-hosts"
		if expired {
			want = "login-required"
		}
		t.Run(want, func(t *testing.T) {
			var streams, refreshes atomic.Int32
			mux := http.NewServeMux()
			mux.Handle("/assets/", Assets())
			mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
				attempt := streams.Add(1)
				if expired && attempt > 1 {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				// Use finite streams so Chrome's virtual clock can run the
				// refresh timer. Don't reconnect a third time during the test.
				if attempt == 1 {
					_, _ = io.WriteString(w, "retry: 50\n")
				} else {
					_, _ = io.WriteString(w, "retry: 30000\n")
				}
				_, _ = io.WriteString(w, "event: ready\ndata: {}\n\n")
				w.(http.Flusher).Flush()
			})
			mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				switch {
				case r.Header.Get("HX-Request") == "true":
					refreshes.Add(1)
					if expired {
						w.Header().Set("HX-Redirect", "/")
						return
					}
					_, _ = io.WriteString(w, `<section id="workspace">fresh-hosts</section>`)
				case expired && refreshes.Load() > 0:
					_, _ = io.WriteString(w, "login-required")
				default:
					_, _ = io.WriteString(w, `<!doctype html><script defer src="/assets/htmx.min.js"></script>
<script defer src="/assets/portal.js"></script><section id="workspace">
<div class="portal-workspace-actions"><a href="/?view=hosts" hx-get="/?view=hosts" hx-target="#workspace" hx-swap="outerHTML">Refresh data</a></div></section>`)
				}
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			defer server.CloseClientConnections()
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, chrome, "--headless", "--disable-background-networking",
				"--no-first-run", "--user-data-dir="+t.TempDir(), "--virtual-time-budget=5000", "--dump-dom", server.URL)
			out, err := cmd.Output()
			if err != nil || streams.Load() < 2 || refreshes.Load() != 1 || !strings.Contains(string(out), want) {
				t.Fatalf("Chrome: %v; streams=%d refreshes=%d, expected %s", err, streams.Load(), refreshes.Load(), want)
			}
		})
	}
}
