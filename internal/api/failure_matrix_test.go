package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mrchypark/ternal/internal/deviceauth"
	"github.com/mrchypark/ternal/internal/store"
	"golang.org/x/crypto/ssh"
)

func TestFailureMatrixExpiredRelayGrantIsDenied(t *testing.T) {
	const relaySecret = "relay-secret-for-expired-grant-test-minimum-32"
	t.Setenv("TERNAL_RELAY_ACCESS_TOKEN", relaySecret)
	ctx := context.Background()
	s, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	expires := time.Now().Add(time.Hour).Unix()
	token, err := s.CreateManufacturingToken(ctx, "", &expires, "system")
	if err != nil {
		t.Fatal(err)
	}
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	device, err := s.EnrollDevice(ctx, token.Token, strings.Repeat("b", 64), "FAILURE-RELAY", "test", "SHA256:"+strings.Repeat("A", 43), base64.StdEncoding.EncodeToString(public), "ops", 22, nil)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := strings.Repeat("a", 64)
	if _, err := s.CreateRelayAccessGrant(ctx, device.HostID, endpoint, "user-1", 1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	req := httptest.NewRequest(http.MethodPost, "/internal/iroh-relay/access", nil)
	req.Header.Set("Authorization", "Bearer "+relaySecret)
	req.Header.Set("X-Iroh-Nodeid", endpoint)
	res := httptest.NewRecorder()
	NewServer(s).RelayRouter().ServeHTTP(res, req)
	if res.Code != http.StatusForbidden || res.Body.String() != "false" {
		t.Fatalf("expired relay grant status/body = %d %q", res.Code, res.Body.String())
	}
}

func TestFailureMatrixInvalidAckSignatureDoesNotInstallGrant(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	expires := time.Now().Add(time.Hour).Unix()
	token, err := s.CreateManufacturingToken(ctx, "", &expires, "system")
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	endpointID, fingerprint := strings.Repeat("c", 64), "SHA256:"+strings.Repeat("C", 43)
	device, err := s.EnrollDevice(ctx, token.Token, endpointID, "FAILURE-ACK", "test", fingerprint, base64.StdEncoding.EncodeToString(public), "ops", 22, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSSHKey(ctx, "user-1", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEYKd11nBOnZgxjuU5AtNj5UWnfHEZGdRjL4pxr9u16D fixture", "SHA256:test"); err != nil {
		t.Fatal(err)
	}
	otherPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherSSHKey, err := ssh.NewPublicKey(otherPublic)
	if err != nil {
		t.Fatal(err)
	}
	otherKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(otherSSHKey)))
	if _, err := s.CreateSSHKey(ctx, "user-2", otherKey, "SHA256:other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAccessGrant(ctx, "request-1", "user-1", device.HostID, "ops", expires, ""); err != nil {
		t.Fatal(err)
	}
	snapshot, digest, generation, err := s.PublishAuthorizedKeysSnapshot(ctx, device.HostID, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snapshot, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEYKd11nBOnZgxjuU5AtNj5UWnfHEZGdRjL4pxr9u16D") || strings.Contains(snapshot, otherKey) {
		t.Fatalf("snapshot included wrong-user key or omitted granted user's key: %q", snapshot)
	}
	assertNotInstalled := func() {
		t.Helper()
		grants, err := s.ListAccessGrants(ctx)
		if err != nil || len(grants) != 1 || grants[0].KeyInstalled {
			t.Fatalf("grants before valid ACK = %#v, err=%v", grants, err)
		}
	}
	assertNotInstalled()

	now := time.Now().Unix()
	body := `{"ssh_user":"ops","generation":` + strconv.FormatInt(generation, 10) + `,"sha256":"` + digest + `"}`
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/agents/authorized-keys/ack", strings.NewReader(body))
	req.Header.Set("X-Ternal-Device-Serial", device.SerialNumber)
	req.Header.Set("X-Ternal-Device-Endpoint-Id", endpointID)
	req.Header.Set("X-Ternal-Device-Ssh-Host-Key-Fingerprint", fingerprint)
	req.Header.Set("X-Ternal-Device-Timestamp", strconv.FormatInt(now, 10))
	// A well-formed signature over the wrong payload must not acknowledge installation.
	req.Header.Set("X-Ternal-Device-Signature", deviceauth.Sign(private, "not the acknowledgement"))
	res := httptest.NewRecorder()
	NewServer(s).Router().ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("invalid signed ACK status/body = %d %q", res.Code, res.Body.String())
	}
	assertNotInstalled()
}

func TestFailureMatrixPolicyDenialCreatesNoSSHGrant(t *testing.T) {
	t.Setenv("TERNAL_DEV_HEADERS", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	expires := time.Now().Add(time.Hour).Unix()
	token, err := s.CreateManufacturingToken(ctx, "", &expires, "system")
	if err != nil {
		t.Fatal(err)
	}
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	device, err := s.EnrollDevice(ctx, token.Token, strings.Repeat("f", 64), "POLICY-DENIED", "test", "SHA256:"+strings.Repeat("F", 43), base64.StdEncoding.EncodeToString(public), "ops", 22, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/access/ssh", strings.NewReader(`{"host_id":"`+device.HostID+`","ssh_user":"ops"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Ternal-User", "operator@example.com")
	req.Header.Set("X-CSRF-Token", "dev-csrf")
	res := httptest.NewRecorder()
	NewServer(s).Router().ServeHTTP(res, req)
	if res.Code != http.StatusNotFound || res.Body.String() != "{\"error\":\"host not found\"}\n" {
		t.Fatalf("policy-denied SSH request status/body = %d %q", res.Code, res.Body.String())
	}
	grants, err := s.ListAccessGrants(ctx)
	if err != nil || len(grants) != 0 {
		t.Fatalf("SSH grants after policy denial = %#v, err=%v", grants, err)
	}
}
