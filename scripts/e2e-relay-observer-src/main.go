package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

var publicID = regexp.MustCompile(`^[a-f0-9-]{1,64}$`)
var endpointID = regexp.MustCompile(`^[a-f0-9]{64}$`)

type admissionBarrier struct {
	dir                 string
	mu                  sync.Mutex
	used                bool
	afterReleaseForTest func()
}

type heldAdmission struct {
	endpoint  string
	challenge string
}

type barrierFailureReason string

const (
	barrierContextCancelled barrierFailureReason = "context_cancelled"
	barrierDeadline         barrierFailureReason = "deadline"
	barrierReleaseMismatch  barrierFailureReason = "release_mismatch"
	barrierMarkerIO         barrierFailureReason = "marker_io"
)

var errReleaseMarkerMismatch = errors.New("release marker mismatch")
var errAdmissionBarrierDeadline = errors.New("admission barrier deadline")

func markerContents(endpoint, challenge, phase string) []byte {
	return []byte(fmt.Sprintf("endpoint=%s\nchallenge=%s\nphase=%s\n", endpoint, challenge, phase))
}

func readRegularFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("marker is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("marker changed while opening")
	}
	return io.ReadAll(f)
}

func writeExclusiveFile(path string, contents []byte) error {
	return writeExclusiveFileWithHook(path, contents, nil)
}

func writeExclusiveFileWithHook(path string, contents []byte, afterStage func()) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".marker-stage-*")
	if err != nil {
		return err
	}
	stage := f.Name()
	defer func() { _ = os.Remove(stage) }()
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	n, err := f.Write(contents)
	if err != nil {
		_ = f.Close()
		return err
	}
	if n != len(contents) {
		_ = f.Close()
		return io.ErrShortWrite
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if afterStage != nil {
		afterStage()
	}
	// A same-directory hard link publishes the completed inode atomically and
	// fails if any destination entry already exists, including a symlink.
	if err := os.Link(stage, path); err != nil {
		return err
	}
	if err := os.Remove(stage); err != nil {
		return fmt.Errorf("remove staged marker: %w", err)
	}
	return nil
}

func barrierWaitFailureReason(err error) barrierFailureReason {
	switch {
	case errors.Is(err, context.Canceled):
		return barrierContextCancelled
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, errAdmissionBarrierDeadline):
		return barrierDeadline
	case errors.Is(err, errReleaseMarkerMismatch):
		return barrierReleaseMismatch
	default:
		return barrierMarkerIO
	}
}

func newAdmissionBarrier(dir string) (*admissionBarrier, error) {
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	return &admissionBarrier{dir: dir}, nil
}

func (b *admissionBarrier) wait(r *http.Request, status int) (heldAdmission, error) {
	if b == nil || status != http.StatusForbidden {
		return heldAdmission{}, nil
	}
	id := r.Header.Get("X-Iroh-Nodeid")
	if !endpointID.MatchString(id) {
		return heldAdmission{}, nil
	}
	expected, err := readRegularFile(filepath.Join(b.dir, "endpoint"))
	if err != nil {
		return heldAdmission{}, fmt.Errorf("read expected endpoint marker: %w", err)
	}
	if id != string(expected) {
		return heldAdmission{}, nil
	}
	if err := r.Context().Err(); err != nil {
		return heldAdmission{}, err
	}
	b.mu.Lock()
	if b.used {
		b.mu.Unlock()
		return heldAdmission{}, nil
	}
	b.used = true
	b.mu.Unlock()
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return heldAdmission{}, fmt.Errorf("create admission challenge: %w", err)
	}
	challenge := hex.EncodeToString(nonce[:])
	held := heldAdmission{endpoint: id, challenge: challenge}
	if err := writeExclusiveFile(filepath.Join(b.dir, "ready"), markerContents(id, challenge, "ready")); err != nil {
		return held, fmt.Errorf("write ready marker: %w", err)
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return held, r.Context().Err()
		case <-timer.C:
			return held, errAdmissionBarrierDeadline
		case <-ticker.C:
			contents, err := readRegularFile(filepath.Join(b.dir, "release"))
			if err == nil {
				if !bytes.Equal(contents, markerContents(id, challenge, "release")) {
					return held, errReleaseMarkerMismatch
				}
				if b.afterReleaseForTest != nil {
					b.afterReleaseForTest()
				}
				if err := r.Context().Err(); err != nil {
					return held, err
				}
				return held, nil
			}
			if !os.IsNotExist(err) {
				return held, fmt.Errorf("read release marker: %w", err)
			}
		}
	}
}

func (b *admissionBarrier) recordForwarded(held heldAdmission) error {
	if b == nil || held.endpoint == "" || held.challenge == "" {
		return fmt.Errorf("invalid held admission")
	}
	contents := []byte(fmt.Sprintf("endpoint=%s\nchallenge=%s\nupstream_status=403\nforwarded_status=403\n", held.endpoint, held.challenge))
	return writeExclusiveFile(filepath.Join(b.dir, "forwarded"), contents)
}

func safeEndpoint(value string) string {
	if endpointID.MatchString(value) {
		return value
	}
	return "invalid"
}

func privateEndpoint(value string, port uint16) (netip.AddrPort, error) {
	addr, err := netip.ParseAddrPort(value)
	if err != nil || addr.Port() != port || !(addr.Addr().IsPrivate() || addr.Addr().IsLoopback()) {
		return netip.AddrPort{}, fmt.Errorf("invalid private endpoint")
	}
	return addr, nil
}

func observeGrant(resp *http.Response) error {
	if resp.Request.Method != http.MethodPost || resp.Request.URL.Path != "/access/relay-grants" || resp.StatusCode != http.StatusCreated {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil {
		return err
	}
	if len(body) > 65536 {
		return fmt.Errorf("relay grant response too large")
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	var grant struct {
		ID       string `json:"id"`
		Host     string `json:"host_id"`
		Endpoint string `json:"client_endpoint_id"`
	}
	if json.Unmarshal(body, &grant) == nil && publicID.MatchString(grant.ID) && publicID.MatchString(grant.Host) && endpointID.MatchString(grant.Endpoint) {
		log.Printf("grant=%s host=%s endpoint=%s", grant.ID, grant.Host, grant.Endpoint)
	}
	return nil
}

func callbackHandler(upstream string, client *http.Client, barrier *admissionBarrier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream, r.Body)
		if err != nil {
			http.Error(w, "request", http.StatusInternalServerError)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, "upstream", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		endpoint := safeEndpoint(r.Header.Get("X-Iroh-Nodeid"))
		log.Printf("endpoint=%s upstream_status=%d", endpoint, resp.StatusCode)
		held, err := barrier.wait(r, resp.StatusCode)
		if err != nil {
			log.Printf("endpoint=%s barrier_wait=failed reason=%s", endpoint, barrierWaitFailureReason(err))
			// The barrier is only an observation gate. Keep the upstream decision
			// and body even when local evidence collection fails.
			held = heldAdmission{}
		}
		w.WriteHeader(resp.StatusCode)
		if _, err := io.Copy(w, resp.Body); err != nil {
			log.Printf("endpoint=%s forwarding=failed", endpoint)
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			log.Printf("endpoint=%s forwarding=failed", endpoint)
			return
		}
		if held.endpoint != "" {
			// This final context check gates local evidence publication after a
			// successful flush; it is not a peer-application ACK. Cancellation
			// after this check is outside this observation boundary.
			if err := r.Context().Err(); err != nil {
				log.Printf("endpoint=%s forwarding=cancelled", endpoint)
				return
			}
			if err := barrier.recordForwarded(held); err != nil {
				log.Printf("endpoint=%s forwarded_evidence=failed", endpoint)
				return
			}
		}
		log.Printf("endpoint=%s forwarded_status=%d", endpoint, resp.StatusCode)
	}
}

func main() {
	callbackBind := flag.String("callback-bind", "127.0.0.1:24382", "private callback listener")
	barrierDir := flag.String("admission-barrier-dir", "", "fresh private directory for one denied admission")
	flag.Parse()
	var barrier *admissionBarrier
	if *barrierDir != "" {
		var err error
		barrier, err = newAdmissionBarrier(*barrierDir)
		if err != nil {
			log.Fatal(err)
		}
	}
	if _, err := privateEndpoint(*callbackBind, 24382); err != nil {
		log.Fatal(err)
	}
	upstream, err := url.Parse("http://127.0.0.1:3000")
	if err != nil {
		log.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.ModifyResponse = observeGrant
	go func() { log.Fatal(http.ListenAndServe("127.0.0.1:24383", proxy)) }()
	http.HandleFunc("/internal/iroh-relay/access", callbackHandler("http://127.0.0.1:24381/internal/iroh-relay/access", http.DefaultClient, barrier))
	log.Fatal(http.ListenAndServe(*callbackBind, nil))
}
