package api

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mrchypark/ternal/internal/deviceauth"
	"github.com/mrchypark/ternal/internal/store"
)

func TestEventsSealClosesBlueStream(t *testing.T) {
	w := httptest.NewRecorder()
	tick := make(chan time.Time, 2)
	tick <- time.Now()
	tick <- time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	checks := 0
	streamEvents(w, ctx, "hosts", nil, nil, tick, func() bool {
		checks++
		return checks < 3
	})
	if ctx.Err() != nil || checks != 3 || w.Body.String() != "event: ready\ndata: {\"view\":\"hosts\"}\n\n: keepalive\n\n" {
		t.Fatalf("expected EOF on seal; checks=%d body=%q", checks, w.Body.String())
	}
	w = httptest.NewRecorder()
	streamEvents(w, ctx, "hosts", nil, nil, tick, func() bool { return false })
	if w.Code != 503 || strings.Contains(w.Body.String(), "event: ready") {
		t.Fatalf("sealed Blue should allow SDK read retry: %d %s", w.Code, w.Body.String())
	}
}

func TestEventsSSEWatchTablesAndEphemeral(t *testing.T) {
	t.Setenv("TERNAL_DEV_HEADERS", "1")
	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := NewServer(s)
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	// Non-admin cannot subscribe to admin-only audit events.
	req403, err := http.NewRequest(http.MethodGet, ts.URL+"/events?view=audit", nil)
	if err != nil {
		t.Fatal(err)
	}
	req403.Header.Set("X-Ternal-User", "regular@example.com")
	resp403, err := ts.Client().Do(req403)
	if err != nil {
		t.Fatal(err)
	}
	resp403.Body.Close()
	if resp403.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /events?view=audit status = %d, want 403", resp403.StatusCode)
	}

	// Subscribe to hosts SSE stream (WatchTables + EphemeralSubscribe).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/events?view=hosts", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Ternal-User", "admin@example.com")
	req.Header.Set("X-Ternal-Admin", "true")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/events?view=hosts status = %d, want 200", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	readEvent := func() (string, string) {
		t.Helper()
		var ev, data string
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				if ev != "" || data != "" {
					return ev, data
				}
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				ev = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				data = strings.TrimPrefix(line, "data: ")
			}
		}
		t.Fatalf("SSE stream ended before event arrived: %v", scanner.Err())
		return "", ""
	}

	ev, data := readEvent()
	if ev != "ready" || !strings.Contains(data, `"hosts"`) {
		t.Fatalf("first event = %q %q, want ready/hosts", ev, data)
	}

	// Trigger WatchTables via CreateHost.
	if _, err := s.CreateHost(ctx, store.NewHost{Name: "sse-host-1", EndpointID: "ep-1", SSHUser: "ops"}, "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	ev, data = readEvent()
	if ev != "update" || !strings.Contains(data, `"hosts"`) {
		t.Fatalf("table update event = %q %q, want update/hosts", ev, data)
	}

	// Trigger EphemeralPublish presence broadcast.
	if err := s.EphemeralPublish(ctx, "presence:hosts", []byte(`{"host_id":"h1","status":"healthy"}`)); err != nil {
		t.Fatal(err)
	}
	ev, data = readEvent()
	if ev != "presence" || !strings.Contains(data, `"healthy"`) {
		t.Fatalf("presence event = %q %q, want presence/healthy", ev, data)
	}

	// Verify /metrics exports ternal_rhiza_ephemeral_drops.
	mResp, err := ts.Client().Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer mResp.Body.Close()
	var metrics strings.Builder
	ms := bufio.NewScanner(mResp.Body)
	for ms.Scan() {
		metrics.WriteString(ms.Text())
		metrics.WriteByte('\n')
	}
	if !strings.Contains(metrics.String(), "ternal_rhiza_ephemeral_drops ") {
		t.Fatalf("/metrics missing ternal_rhiza_ephemeral_drops:\n%s", metrics.String())
	}
}

func TestAgentAuthorizedKeysWaitWakesOnGrant(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	expires := time.Now().Add(time.Hour).Unix()
	token, err := s.CreateManufacturingToken(ctx, "", &expires, "system")
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := strings.Repeat("a", 64)
	fp := "SHA256:" + strings.Repeat("A", 43)
	device, err := s.EnrollDevice(ctx, token.Token, endpoint, "AGENT-WAIT-1", "agent-wait-host", fp, base64.StdEncoding.EncodeToString(pub), "ops", 22, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSSHKey(ctx, "user-1", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl test@ternal.local", "SHA256:user1"); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(NewServer(s).Router())
	defer ts.Close()

	fetch := func(query string) (*http.Response, error) {
		now := time.Now().Unix()
		payload := deviceauth.AuthorizedKeysPayload(device.SerialNumber, endpoint, fp, now, "ops")
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/agents/authorized-keys?"+query, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Ternal-Device-Serial", device.SerialNumber)
		req.Header.Set("X-Ternal-Device-Endpoint-Id", endpoint)
		req.Header.Set("X-Ternal-Device-Ssh-Host-Key-Fingerprint", fp)
		req.Header.Set("X-Ternal-Device-Timestamp", strconv.FormatInt(now, 10))
		req.Header.Set("X-Ternal-Device-Signature", deviceauth.Sign(priv, payload))
		return ts.Client().Do(req)
	}

	// Initial snapshot generation before any grant.
	r1, err := fetch("ssh_user=ops")
	if err != nil {
		t.Fatal(err)
	}
	gen1 := r1.Header.Get("X-Ternal-Authorized-Keys-Generation")
	r1.Body.Close()
	if r1.StatusCode != http.StatusOK || gen1 == "" {
		t.Fatalf("initial snapshot status=%d gen=%q", r1.StatusCode, gen1)
	}

	// Start long-poll wait; issue grant 100ms later and verify immediate WatchTables wakeup.
	done := make(chan string, 1)
	start := time.Now()
	go func() {
		r2, err := fetch("ssh_user=ops&wait=1&after_generation=" + gen1)
		if err != nil {
			done <- "err:" + err.Error()
			return
		}
		defer r2.Body.Close()
		done <- r2.Header.Get("X-Ternal-Authorized-Keys-Generation")
	}()

	time.Sleep(100 * time.Millisecond)
	if _, err := s.IssueSSHAccess(ctx, "user-1", device.HostID, "ops", time.Now().Add(5*time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}

	select {
	case gen2 := <-done:
		if strings.HasPrefix(gen2, "err:") || gen2 == "" || gen2 == gen1 {
			t.Fatalf("expected new generation after grant, got %q (prev %q)", gen2, gen1)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("WatchTables wakeup too slow: %v", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WatchTables wakeup on /agents/authorized-keys?wait=1")
	}
}

func TestEventsSSESurvivesServerWriteTimeout(t *testing.T) {
	t.Setenv("TERNAL_DEV_HEADERS", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	s, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:      NewServer(s).Router(),
		WriteTimeout: 150 * time.Millisecond,
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/events?view=hosts", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Ternal-User", "admin@example.com")
	req.Header.Set("X-Ternal-Groups", "ternal-admins")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /events failed: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	readEvent := func() (string, error) {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return "", err
			}
			if strings.HasPrefix(line, "event: ") {
				return strings.TrimSpace(strings.TrimPrefix(line, "event: ")), nil
			}
		}
	}

	ev, err := readEvent()
	if err != nil || ev != "ready" {
		t.Fatalf("initial SSE event = (%q, %v), want ready", ev, err)
	}

	// Wait longer than WriteTimeout (150ms) and verify SSE still delivers updates.
	time.Sleep(250 * time.Millisecond)
	if _, err := s.CreateHost(ctx, store.NewHost{Name: "sse-timeout-host", EndpointID: strings.Repeat("d", 64), SSHUser: "ops"}, "system"); err != nil {
		t.Fatal(err)
	}
	ev, err = readEvent()
	if err != nil || ev != "update" {
		t.Fatalf("post-WriteTimeout SSE event = (%q, %v), want update", ev, err)
	}
}
