package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mrchypark/ternal/internal/deviceauth"
	"github.com/mrchypark/ternal/internal/transportidentity"
)

const failureMatrixKeys = "expiry-time=\"20330101000000Z\" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEYKd11nBOnZgxjuU5AtNj5UWnfHEZGdRjL4pxr9u16D fixture\n"

func TestFailureMatrixInstallFailureDoesNotAcknowledge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "authorized_keys")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	ackCount := 0
	server := authorizedKeysFailureFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/agents/authorized-keys" {
			if err := os.Remove(path + ".ternal-lock"); err != nil {
				t.Error(err)
				return
			}
			if err := os.Remove(filepath.Dir(path)); err != nil {
				t.Error(err)
				return
			}
			if err := os.WriteFile(filepath.Dir(path), []byte("not a directory"), 0600); err != nil {
				t.Error(err)
				return
			}
			writeAuthorizedKeysSnapshot(w)
			return
		}
		if r.URL.Path == "/agents/authorized-keys/ack" {
			ackCount++
		}
		http.NotFound(w, r)
	})
	cfg := failureMatrixConfig(t, dir, server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := syncAuthorizedKeys(ctx, cfg, path); err == nil {
		t.Fatal("failed installation was reported as success")
	}
	if ackCount != 0 {
		t.Fatalf("server received %d ACKs after failed installation", ackCount)
	}
}

func TestFailureMatrixRejectedSignedAckBlocksSuccess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "authorized_keys")
	ackCount := 0
	var cfg config
	server := authorizedKeysFailureFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agents/authorized-keys":
			writeAuthorizedKeysSnapshot(w)
		case "/agents/authorized-keys/ack":
			ackCount++
			private, identity, endpointID, err := loadDevice(cfg)
			if err != nil {
				t.Errorf("load ACK signing identity: %v", err)
				return
			}
			var ack struct {
				SSHUser    string `json:"ssh_user"`
				Generation int64  `json:"generation"`
				SHA256     string `json:"sha256"`
			}
			if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
				t.Errorf("decode ACK: %v", err)
				return
			}
			timestamp, err := strconv.ParseInt(r.Header.Get("X-Ternal-Device-Timestamp"), 10, 64)
			if err != nil {
				t.Errorf("parse ACK timestamp: %v", err)
				return
			}
			payload := deviceauth.AuthorizedKeysAckPayload(identity.Serial, endpointID, identity.HostKeyFingerprint, timestamp, ack.SSHUser, ack.Generation, ack.SHA256)
			if err := deviceauth.Verify(deviceauth.PublicKey(private), payload, r.Header.Get("X-Ternal-Device-Signature")); err != nil {
				t.Errorf("agent ACK signature invalid: %v", err)
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	})
	cfg = failureMatrixConfig(t, dir, server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := syncAuthorizedKeys(ctx, cfg, path); err == nil {
		t.Fatal("rejected ACK was reported as success")
	}
	if ackCount != 1 {
		t.Fatalf("ACK requests = %d, want 1", ackCount)
	}
	installed, err := os.ReadFile(path)
	if err != nil || string(installed) != failureMatrixKeys {
		t.Fatalf("installed snapshot = %q, err=%v", installed, err)
	}
}

func TestFailureMatrixStalledAckHonorsContextDeadline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "authorized_keys")
	ackSeen := make(chan struct{}, 1)
	releaseHandler := make(chan struct{})
	release := func() {
		select {
		case <-releaseHandler:
		default:
			close(releaseHandler)
		}
	}
	defer release()
	handlerDone := make(chan struct{})
	server := authorizedKeysFailureFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agents/authorized-keys":
			writeAuthorizedKeysSnapshot(w)
		case "/agents/authorized-keys/ack":
			ackSeen <- struct{}{}
			defer close(handlerDone)
			select {
			case <-r.Context().Done():
			case <-releaseHandler:
			}
		default:
			http.NotFound(w, r)
		}
	})
	cfg := failureMatrixConfig(t, dir, server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := syncAuthorizedKeys(ctx, cfg, path)
	if err == nil {
		t.Fatal("stalled ACK was reported as success")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("stalled ACK returned after %s, want within 2s", elapsed)
	}
	if ctx.Err() == nil {
		t.Fatal("ACK request returned before the test context deadline")
	}
	select {
	case <-ackSeen:
	default:
		t.Fatal("ACK handler was not reached")
	}
	release()
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("ACK handler did not exit after explicit release")
	}
}

func authorizedKeysFailureFixture(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func writeAuthorizedKeysSnapshot(w http.ResponseWriter) {
	digest := sha256.Sum256([]byte(failureMatrixKeys))
	w.Header().Set("X-Ternal-Authorized-Keys-Generation", "1")
	w.Header().Set("X-Ternal-Authorized-Keys-Sha256", hex.EncodeToString(digest[:]))
	_, _ = fmt.Fprint(w, failureMatrixKeys)
}

func failureMatrixConfig(t *testing.T, dir, apiURL string) config {
	t.Helper()
	home := filepath.Join(dir, "home")
	t.Setenv("HOME", home)
	keyDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := transportidentity.Load(keyDir); err != nil {
		t.Fatal(err)
	}
	deviceKey := filepath.Join(dir, "device.key")
	if _, err := deviceauth.GenerateKey(deviceKey); err != nil {
		t.Fatal(err)
	}
	identityPath := filepath.Join(dir, "device.json")
	if err := deviceauth.WriteIdentity(identityPath, deviceauth.Identity{Serial: "FAILURE-MATRIX", HostKeyFingerprint: "SHA256:" + "A"}); err != nil {
		t.Fatal(err)
	}
	pigeons := filepath.Join(dir, "pigeons")
	_, endpointID, err := transportidentity.Load(keyDir)
	if err != nil {
		t.Fatal(err)
	}
	endpointIDCacheMu.Lock()
	endpointIDCache[pigeons] = endpointID
	endpointIDCacheMu.Unlock()
	t.Cleanup(func() {
		endpointIDCacheMu.Lock()
		delete(endpointIDCache, pigeons)
		endpointIDCacheMu.Unlock()
	})
	return config{APIURL: apiURL, Pigeons: pigeons, DeviceKey: deviceKey, IdentityFile: identityPath, SSHUser: "ops"}
}
