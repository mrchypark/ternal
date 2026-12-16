package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestObserveGrant(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		want     bool
	}{{strings.Repeat("a", 64), true}, {"invalid", false}} {
		body := `{"id":"a-1","host_id":"b-2","client_endpoint_id":"` + tc.endpoint + `","secret":"do-not-log"}`
		var logs bytes.Buffer
		old := log.Writer()
		log.SetOutput(&logs)
		resp := &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(body)), Request: &http.Request{Method: http.MethodPost, URL: &url.URL{Path: "/access/relay-grants"}}}
		err := observeGrant(resp)
		log.SetOutput(old)
		got, readErr := io.ReadAll(resp.Body)
		if err != nil || readErr != nil || string(got) != body {
			t.Fatalf("response copy changed: bytes=%d err=%v read_err=%v", len(got), err, readErr)
		}
		if strings.Contains(logs.String(), "do-not-log") || strings.Contains(logs.String(), "grant=a-1") != tc.want {
			t.Fatalf("unexpected log: %q", logs.String())
		}
	}
}

func newTestBarrier(t *testing.T, id string) (*admissionBarrier, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "barrier")
	b, err := newAdmissionBarrier(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "endpoint"), []byte(id), 0600); err != nil {
		t.Fatal(err)
	}
	return b, dir
}

func newTestUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Status") == "ok" {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "allowed")
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "denied")
	}))
}

func callbackRequest(ctx context.Context, endpoint, status string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	r.Header.Set("X-Iroh-Nodeid", endpoint)
	r.Header.Set("X-Status", status)
	return r
}

func waitForReady(t *testing.T, dir, endpoint string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := readRegularFile(filepath.Join(dir, "ready"))
		if err == nil {
			lines := strings.Split(string(data), "\n")
			if len(lines) != 4 || lines[0] != "endpoint="+endpoint || lines[2] != "phase=ready" || lines[3] != "" {
				t.Fatalf("malformed ready marker")
			}
			token := strings.TrimPrefix(lines[1], "challenge=")
			if len(token) != 64 || strings.Trim(token, "0123456789abcdef") != "" {
				t.Fatalf("invalid ready challenge")
			}
			return token
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("barrier did not become ready")
	return ""
}

func writeTestRelease(t *testing.T, dir, endpoint, challenge string) {
	t.Helper()
	if err := writeExclusiveFile(filepath.Join(dir, "release"), markerContents(endpoint, challenge, "release")); err != nil {
		t.Fatal(err)
	}
}

type callbackResult struct {
	response *httptest.ResponseRecorder
}

func startCallback(h http.HandlerFunc, r *http.Request) <-chan callbackResult {
	done := make(chan callbackResult, 1)
	go func() {
		w := httptest.NewRecorder()
		h(w, r)
		done <- callbackResult{response: w}
	}()
	return done
}

func awaitCallback(t *testing.T, done <-chan callbackResult) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case result := <-done:
		return result.response
	case <-time.After(3 * time.Second):
		t.Fatal("callback handler did not finish")
		return nil
	}
}

func isUpstreamDeniedResponse(response *httptest.ResponseRecorder) bool {
	return response.Code == http.StatusForbidden && response.Body.String() == "denied"
}

func TestNewAdmissionBarrierRequiresFreshDirectory(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "existing")
	if err := os.Mkdir(existing, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := newAdmissionBarrier(existing); err == nil {
		t.Fatal("existing directory accepted")
	}
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := newAdmissionBarrier(link); err == nil {
		t.Fatal("symlink directory accepted")
	}
}

func TestCallbackHandlerReleaseForwards403AndRecordsEvidence(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	upstream := newTestUpstream(t)
	defer upstream.Close()
	h := callbackHandler(upstream.URL, upstream.Client(), b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startCallback(h, callbackRequest(ctx, id, ""))
	token := waitForReady(t, dir, id)
	select {
	case result := <-done:
		t.Fatalf("callback returned before release: %d", result.response.Code)
	default:
	}
	writeTestRelease(t, dir, id, token)
	response := awaitCallback(t, done)
	if !isUpstreamDeniedResponse(response) {
		t.Fatalf("unexpected forwarded upstream response: status=%d body_preserved=%t", response.Code, response.Body.String() == "denied")
	}
	want := []byte(fmt.Sprintf("endpoint=%s\nchallenge=%s\nupstream_status=403\nforwarded_status=403\n", id, token))
	got, err := readRegularFile(filepath.Join(dir, "forwarded"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("forwarded evidence mismatch: bytes=%d err=%v", len(got), err)
	}
	expectedPath := filepath.Join(dir, "expected-forwarded")
	if err := os.WriteFile(expectedPath, want, 0600); err != nil {
		t.Fatal(err)
	}
	assertForwardedMarkerWithShell(t, filepath.Join(dir, "forwarded"), expectedPath)
}

func assertForwardedMarkerWithShell(t *testing.T, marker, expected string) {
	t.Helper()
	script := filepath.Join("..", "..", "deploy", "e2e", "unified-relay-assertions.test.sh")
	cmd := exec.Command("sh", script, "--check-forwarded-marker", marker, expected)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shared shell marker assertion failed: %v: %s", err, output)
	}
}

func TestWriteExclusiveFilePublishesOnlyCompleteMarker(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ready")
	contents := markerContents(strings.Repeat("a", 64), strings.Repeat("b", 64), "ready")
	staged := make(chan struct{})
	publish := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- writeExclusiveFileWithHook(path, contents, func() {
			close(staged)
			<-publish
		})
	}()
	select {
	case <-staged:
	case err := <-result:
		t.Fatalf("marker write failed before staging completed: %v", err)
	case <-time.After(3 * time.Second):
		close(publish)
		t.Fatal("marker writer did not reach atomic publication boundary")
	}
	if _, err := readRegularFile(path); !os.IsNotExist(err) {
		close(publish)
		if err := <-result; err != nil {
			t.Fatalf("marker writer failed: %v", err)
		}
		t.Fatalf("consumer observed marker before atomic publication: err=%v", err)
	}
	close(publish)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	got, err := readRegularFile(path)
	if err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("published marker is incomplete: bytes=%d err=%v", len(got), err)
	}
}

func TestWriteExclusiveFileDoesNotReplaceExistingOrSymlink(t *testing.T) {
	for _, tc := range []struct {
		name     string
		makePath func(t *testing.T, dir, path string)
		check    func(t *testing.T, path string)
	}{
		{
			name: "existing regular file",
			makePath: func(t *testing.T, _, path string) {
				t.Helper()
				if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, path string) {
				t.Helper()
				got, err := os.ReadFile(path)
				if err != nil || string(got) != "preserve" {
					t.Fatalf("existing target changed: bytes=%d err=%v", len(got), err)
				}
			},
		},
		{
			name: "symlink target",
			makePath: func(t *testing.T, dir, path string) {
				t.Helper()
				target := filepath.Join(dir, "target")
				if err := os.WriteFile(target, []byte("preserve"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, path string) {
				t.Helper()
				if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("symlink target replaced: info=%v err=%v", info, err)
				}
				got, err := os.ReadFile(path)
				if err != nil || string(got) != "preserve" {
					t.Fatalf("symlink referent changed: bytes=%d err=%v", len(got), err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "marker")
			tc.makePath(t, dir, path)
			if err := writeExclusiveFile(path, []byte("replacement")); err == nil {
				t.Fatal("existing destination was replaced")
			}
			tc.check(t, path)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 && tc.name == "existing regular file" || len(entries) != 2 && tc.name == "symlink target" {
				t.Fatalf("staging marker was not cleaned: entries=%d", len(entries))
			}
		})
	}
}

func TestBarrierWaitFailureReasonsAreSanitized(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want barrierFailureReason
	}{
		{context.Canceled, barrierContextCancelled},
		{context.DeadlineExceeded, barrierDeadline},
		{errAdmissionBarrierDeadline, barrierDeadline},
		{errReleaseMarkerMismatch, barrierReleaseMismatch},
		{fmt.Errorf("private path and challenge omitted: %w", os.ErrPermission), barrierMarkerIO},
	} {
		if got := barrierWaitFailureReason(tc.err); got != tc.want {
			t.Errorf("reason=%q want=%q", got, tc.want)
		}
	}
}

func TestCallbackHandlerPartialReleasePublicationReproducesMismatch(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	upstream := newTestUpstream(t)
	defer upstream.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startCallback(callbackHandler(upstream.URL, upstream.Client(), b), callbackRequest(ctx, id, ""))
	challenge := waitForReady(t, dir, id)
	partial, err := os.OpenFile(filepath.Join(dir, "release"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	partialBytes, err := readRegularFile(filepath.Join(dir, "release"))
	if err != nil || len(partialBytes) != 0 {
		t.Fatalf("controlled partial release was not observable: bytes=%d err=%v", len(partialBytes), err)
	}
	var logs bytes.Buffer
	oldLogWriter := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldLogWriter)
	response := awaitCallback(t, done)
	if err := partial.Close(); err != nil {
		t.Fatal(err)
	}
	if !isUpstreamDeniedResponse(response) {
		t.Fatalf("partial release changed upstream response: status=%d body_preserved=%t", response.Code, response.Body.String() == "denied")
	}
	if !strings.Contains(logs.String(), "barrier_wait=failed reason=release_mismatch") || strings.Contains(logs.String(), challenge) || strings.Contains(logs.String(), dir) {
		t.Fatalf("partial release failure reason was not sanitized/classified: %q", logs.String())
	}
	if _, err := os.Lstat(filepath.Join(dir, "forwarded")); !os.IsNotExist(err) {
		t.Fatalf("partial release created forwarded evidence: %v", err)
	}
}

func TestCallbackHandlerOtherEndpointAndOKDoNotConsumeBarrier(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	upstream := newTestUpstream(t)
	defer upstream.Close()
	h := callbackHandler(upstream.URL, upstream.Client(), b)
	for _, tc := range []struct {
		endpoint string
		status   string
		want     int
		body     string
	}{{strings.Repeat("b", 64), "", http.StatusForbidden, "denied"}, {id, "ok", http.StatusOK, "allowed"}} {
		response := httptest.NewRecorder()
		h(response, callbackRequest(context.Background(), tc.endpoint, tc.status))
		if response.Code != tc.want || response.Body.String() != tc.body {
			t.Fatalf("endpoint=%s status=%d body=%q", tc.endpoint, response.Code, response.Body.String())
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "ready")); !os.IsNotExist(err) {
		t.Fatalf("nonmatching request created ready marker: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startCallback(h, callbackRequest(ctx, id, ""))
	token := waitForReady(t, dir, id)
	writeTestRelease(t, dir, id, token)
	if response := awaitCallback(t, done); response.Code != http.StatusForbidden {
		t.Fatalf("matching request status=%d", response.Code)
	}
	if _, err := readRegularFile(filepath.Join(dir, "forwarded")); err != nil {
		t.Fatalf("matching request did not record evidence: %v", err)
	}
}

func TestCallbackHandlerCancellationAndDeadlinePreserve403WithoutEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		stop func(context.CancelFunc)
	}{
		{name: "cancel", ctx: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, stop: func(cancel context.CancelFunc) { cancel() }},
		{name: "deadline", ctx: func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 2*time.Second)
		}, stop: func(context.CancelFunc) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := strings.Repeat("a", 64)
			b, dir := newTestBarrier(t, id)
			upstream := newTestUpstream(t)
			defer upstream.Close()
			ctx, cancel := tc.ctx()
			defer cancel()
			done := startCallback(callbackHandler(upstream.URL, upstream.Client(), b), callbackRequest(ctx, id, ""))
			waitForReady(t, dir, id)
			tc.stop(cancel)
			response := awaitCallback(t, done)
			if !isUpstreamDeniedResponse(response) {
				t.Fatalf("cancelled barrier changed upstream response: status=%d body_preserved=%t", response.Code, response.Body.String() == "denied")
			}
			if _, err := os.Lstat(filepath.Join(dir, "forwarded")); !os.IsNotExist(err) {
				t.Fatalf("cancelled barrier created forwarded evidence: %v", err)
			}
		})
	}
}

func TestCallbackHandlerReleaseBoundaryCancellationPreserves403(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	upstream := newTestUpstream(t)
	defer upstream.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.afterReleaseForTest = cancel
	done := startCallback(callbackHandler(upstream.URL, upstream.Client(), b), callbackRequest(ctx, id, ""))
	token := waitForReady(t, dir, id)
	writeTestRelease(t, dir, id, token)
	response := awaitCallback(t, done)
	if !isUpstreamDeniedResponse(response) {
		t.Fatalf("release/cancel boundary changed upstream response: status=%d body_preserved=%t", response.Code, response.Body.String() == "denied")
	}
	if _, err := os.Lstat(filepath.Join(dir, "forwarded")); !os.IsNotExist(err) {
		t.Fatalf("release/cancel boundary created forwarded evidence: %v", err)
	}
}

type failingResponseWriter struct {
	header     http.Header
	status     int
	failWrite  bool
	failFlush  bool
	body       bytes.Buffer
	flushError error
}

func (w *failingResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *failingResponseWriter) WriteHeader(status int) { w.status = status }

func (w *failingResponseWriter) Write(p []byte) (int, error) {
	if w.failWrite {
		return 0, w.flushError
	}
	return w.body.Write(p)
}

func (w *failingResponseWriter) FlushError() error {
	if w.failFlush {
		return w.flushError
	}
	return nil
}

func TestCallbackHandlerForwardingFailureHasNoEvidence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failWrite bool
		failFlush bool
	}{
		{name: "body write", failWrite: true},
		{name: "flush", failFlush: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := strings.Repeat("a", 64)
			b, dir := newTestBarrier(t, id)
			upstream := newTestUpstream(t)
			defer upstream.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := &failingResponseWriter{failWrite: tc.failWrite, failFlush: tc.failFlush, flushError: fmt.Errorf("simulated response write failure")}
			done := make(chan struct{}, 1)
			go func() {
				callbackHandler(upstream.URL, upstream.Client(), b)(w, callbackRequest(ctx, id, ""))
				done <- struct{}{}
			}()
			token := waitForReady(t, dir, id)
			writeTestRelease(t, dir, id, token)
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("handler did not finish")
			}
			if w.status != http.StatusForbidden {
				t.Fatalf("status=%d", w.status)
			}
			if _, err := os.Lstat(filepath.Join(dir, "forwarded")); !os.IsNotExist(err) {
				t.Fatalf("forwarding failure created evidence: %v", err)
			}
		})
	}
}

type cancellingFlushWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancellingFlushWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *cancellingFlushWriter) WriteHeader(status int) { w.status = status }

func (w *cancellingFlushWriter) Write(p []byte) (int, error) { return w.body.Write(p) }

func (w *cancellingFlushWriter) FlushError() error {
	w.cancel()
	return nil
}

func TestCallbackHandlerFlushCancellationHasNoEvidence(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	upstream := newTestUpstream(t)
	defer upstream.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &cancellingFlushWriter{cancel: cancel}
	done := make(chan struct{}, 1)
	go func() {
		callbackHandler(upstream.URL, upstream.Client(), b)(w, callbackRequest(ctx, id, ""))
		done <- struct{}{}
	}()
	token := waitForReady(t, dir, id)
	writeTestRelease(t, dir, id, token)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not finish")
	}
	if w.status != http.StatusForbidden {
		t.Fatalf("status=%d", w.status)
	}
	if _, err := os.Lstat(filepath.Join(dir, "forwarded")); !os.IsNotExist(err) {
		t.Fatalf("flush cancellation created forwarded evidence: %v", err)
	}
}

func TestCallbackHandlerInvalidReleaseMarkerPreserves403(t *testing.T) {
	for _, tc := range []struct {
		name string
		put  func(t *testing.T, dir, id, token string)
	}{
		{name: "wrong content", put: func(t *testing.T, dir, id, token string) {
			t.Helper()
			if err := writeExclusiveFile(filepath.Join(dir, "release"), markerContents(id, token, "wrong")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "symlink", put: func(t *testing.T, dir, _, _ string) {
			t.Helper()
			target := filepath.Join(dir, "target")
			if err := os.WriteFile(target, []byte("release"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, "release")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := strings.Repeat("a", 64)
			b, dir := newTestBarrier(t, id)
			upstream := newTestUpstream(t)
			defer upstream.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := startCallback(callbackHandler(upstream.URL, upstream.Client(), b), callbackRequest(ctx, id, ""))
			token := waitForReady(t, dir, id)
			tc.put(t, dir, id, token)
			response := awaitCallback(t, done)
			if !isUpstreamDeniedResponse(response) {
				t.Fatalf("invalid release changed upstream response: status=%d body_preserved=%t", response.Code, response.Body.String() == "denied")
			}
			if _, err := os.Lstat(filepath.Join(dir, "forwarded")); !os.IsNotExist(err) {
				t.Fatalf("invalid release created forwarded evidence: %v", err)
			}
		})
	}
}

func TestCallbackHandlerReadyMarkerCollisionPreserves403(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	if err := os.WriteFile(filepath.Join(dir, "ready"), []byte("replaced marker"), 0600); err != nil {
		t.Fatal(err)
	}
	upstream := newTestUpstream(t)
	defer upstream.Close()
	response := httptest.NewRecorder()
	callbackHandler(upstream.URL, upstream.Client(), b)(response, callbackRequest(context.Background(), id, ""))
	if !isUpstreamDeniedResponse(response) {
		t.Fatalf("ready marker collision changed upstream response: status=%d body_preserved=%t", response.Code, response.Body.String() == "denied")
	}
	if _, err := os.Lstat(filepath.Join(dir, "forwarded")); !os.IsNotExist(err) {
		t.Fatalf("ready marker collision created forwarded evidence: %v", err)
	}
}

func TestCallbackHandlerSymlinkEndpointMarkerFailsClosed(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	endpointPath := filepath.Join(dir, "endpoint")
	target := filepath.Join(dir, "endpoint-target")
	if err := os.Rename(endpointPath, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, endpointPath); err != nil {
		t.Fatal(err)
	}
	upstream := newTestUpstream(t)
	defer upstream.Close()
	response := httptest.NewRecorder()
	callbackHandler(upstream.URL, upstream.Client(), b)(response, callbackRequest(context.Background(), id, ""))
	if !isUpstreamDeniedResponse(response) {
		t.Fatalf("symlink endpoint marker changed upstream response: status=%d body_preserved=%t", response.Code, response.Body.String() == "denied")
	}
	if _, err := os.Lstat(filepath.Join(dir, "ready")); !os.IsNotExist(err) {
		t.Fatalf("symlink endpoint marker created ready evidence: %v", err)
	}
}

func TestCallbackHandlerForwardedEvidenceCollisionFailsClosed(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	upstream := newTestUpstream(t)
	defer upstream.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startCallback(callbackHandler(upstream.URL, upstream.Client(), b), callbackRequest(ctx, id, ""))
	token := waitForReady(t, dir, id)
	forwarded := filepath.Join(dir, "forwarded")
	if err := os.WriteFile(forwarded, []byte("replaced marker"), 0600); err != nil {
		t.Fatal(err)
	}
	writeTestRelease(t, dir, id, token)
	if response := awaitCallback(t, done); response.Code != http.StatusForbidden {
		t.Fatalf("response status=%d", response.Code)
	}
	got, err := readRegularFile(forwarded)
	if err != nil || string(got) != "replaced marker" {
		t.Fatalf("marker collision changed evidence=%q err=%v", got, err)
	}
}

func TestCallbackHandlerSameIDRequestsOnlyFirstIsHeld(t *testing.T) {
	id := strings.Repeat("a", 64)
	b, dir := newTestBarrier(t, id)
	upstream := newTestUpstream(t)
	defer upstream.Close()
	h := callbackHandler(upstream.URL, upstream.Client(), b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := startCallback(h, callbackRequest(ctx, id, ""))
	token := waitForReady(t, dir, id)
	second := startCallback(h, callbackRequest(context.Background(), id, ""))
	if response := awaitCallback(t, second); response.Code != http.StatusForbidden {
		t.Fatalf("second request status=%d", response.Code)
	}
	if _, err := os.Lstat(filepath.Join(dir, "forwarded")); !os.IsNotExist(err) {
		t.Fatalf("second request created evidence before first release: %v", err)
	}
	select {
	case response := <-first:
		t.Fatalf("first request was not held: status=%d", response.response.Code)
	default:
	}
	writeTestRelease(t, dir, id, token)
	if response := awaitCallback(t, first); response.Code != http.StatusForbidden {
		t.Fatalf("first request status=%d", response.Code)
	}
	want := []byte(fmt.Sprintf("endpoint=%s\nchallenge=%s\nupstream_status=403\nforwarded_status=403\n", id, token))
	got, err := readRegularFile(filepath.Join(dir, "forwarded"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("first request evidence mismatch: bytes=%d err=%v", len(got), err)
	}
	third := httptest.NewRecorder()
	h(third, callbackRequest(context.Background(), id, ""))
	if third.Code != http.StatusForbidden {
		t.Fatalf("subsequent request status=%d", third.Code)
	}
	gotAfter, err := readRegularFile(filepath.Join(dir, "forwarded"))
	if err != nil || !bytes.Equal(gotAfter, want) {
		t.Fatalf("subsequent request changed evidence: bytes=%d err=%v", len(gotAfter), err)
	}
}

func TestPrivateEndpoint(t *testing.T) {
	for _, tc := range []struct {
		address string
		valid   bool
	}{
		{"127.0.0.1:24382", true}, {"10.1.2.3:24382", true}, {"[fd00::1]:24382", true},
		{"0.0.0.0:24382", false}, {"8.8.8.8:24382", false}, {"example.com:24382", false}, {"10.1.2.3:1", false},
	} {
		_, err := privateEndpoint(tc.address, 24382)
		if (err == nil) != tc.valid {
			t.Errorf("privateEndpoint(%q) error=%v", tc.address, err)
		}
	}
}

func TestSafeEndpoint(t *testing.T) {
	valid := strings.Repeat("a", 64)
	if safeEndpoint(valid) != valid || safeEndpoint("token\nforged") != "invalid" || safeEndpoint(strings.Repeat("F", 64)) != "invalid" {
		t.Fatal("callback endpoint log was not sanitized")
	}
}
