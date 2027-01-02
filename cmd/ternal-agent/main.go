package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mrchypark/ternal/internal/deviceauth"
	"github.com/mrchypark/ternal/internal/transportidentity"
	"golang.org/x/crypto/ssh"
)

const defaultAPIURL = "http://127.0.0.1:3000"

// authorizedKeysMaxBytes mirrors the server snapshot budget: anything
// larger is refused, never truncated.
const authorizedKeysMaxBytes = 1 << 20

type config struct {
	APIURL                 string
	Pigeons                string
	DeviceKey              string
	IdentityFile           string
	AuthorizedKeysPath     string
	SSHUser                string
	SSHPort                uint16
	RelayURLs              []string
	ExtraRelayURLs         []string
	HeartbeatEvery         time.Duration
	RestartBackoff         time.Duration
	StatusFile             string
	ManufacturingTokenFile string
}

type enrollmentResponse struct {
	ID           string `json:"id"`
	HostID       string `json:"host_id"`
	SerialNumber string `json:"serial_number"`
}

type runtimeStatus struct {
	Service    string `json:"service"`
	EndpointID string `json:"endpoint_id"`
	Child      string `json:"child"`
	LastError  string `json:"last_error,omitempty"`
	UpdatedAt  int64  `json:"updated_at"`
}

type authorizedKeysState struct {
	Generation int64  `json:"generation"`
	SHA256     string `json:"sha256"`
}

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "ternal-agent: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ternal-agent device-keygen|enroll|heartbeat|sync-authorized-keys|run|status")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	switch args[0] {
	case "device-keygen":
		path := cfg.DeviceKey
		if len(args) == 2 {
			path = args[1]
		} else if len(args) != 1 {
			return errors.New("usage: ternal-agent device-keygen [path]")
		}
		public, err := deviceauth.GenerateKey(path)
		if err != nil {
			return err
		}
		fmt.Printf("device_public_key\t%s\n", public)
		return nil
	case "enroll":
		if len(args) != 2 && len(args) != 3 {
			return errors.New("usage: ternal-agent enroll <ssh-host-key-fingerprint> [serial] (token is read from TERNAL_MANUFACTURING_TOKEN_FILE)")
		}
		serial := ""
		if len(args) == 3 {
			serial = args[2]
		}
		token, err := readEnrollmentToken(cfg.ManufacturingTokenFile)
		if err != nil {
			return err
		}
		return enroll(ctx, cfg, serial, token, args[1])
	case "heartbeat":
		return heartbeat(ctx, cfg, "healthy")
	case "sync-authorized-keys":
		path := cfg.AuthorizedKeysPath
		if len(args) == 2 {
			path = args[1]
		} else if len(args) != 1 {
			return errors.New("usage: ternal-agent sync-authorized-keys [path]")
		}
		return syncAuthorizedKeys(ctx, cfg, path)
	case "run":
		return supervise(ctx, cfg)
	case "status":
		data, err := os.ReadFile(cfg.StatusFile)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(data)
		return err
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func loadConfig() (config, error) {
	configHome, err := os.UserConfigDir()
	if err != nil {
		return config{}, err
	}
	key := envOr("TERNAL_DEVICE_KEY_FILE", filepath.Join(configHome, "ternal", "device.key"))
	identityFile := envOr("TERNAL_DEVICE_IDENTITY_FILE", deviceauth.IdentityPath(key))
	sshPort, err := parsePort(envOr("TERNAL_AGENT_SSH_PORT", "22"))
	if err != nil {
		return config{}, err
	}
	heartbeatEvery, err := parsePositiveDuration("TERNAL_AGENT_HEARTBEAT_SECONDS", 60*time.Second)
	if err != nil {
		return config{}, err
	}
	restartBackoff, err := parsePositiveDuration("TERNAL_AGENT_RESTART_BACKOFF_SECONDS", 5*time.Second)
	if err != nil {
		return config{}, err
	}
	apiURL := strings.TrimSuffix(envOr("TERNAL_API_URL", defaultAPIURL), "/")
	parsedAPI, err := url.Parse(apiURL)
	if err != nil || parsedAPI.Scheme == "" || parsedAPI.Host == "" || parsedAPI.User != nil || parsedAPI.RawQuery != "" || parsedAPI.Fragment != "" {
		return config{}, errors.New("invalid TERNAL_API_URL")
	}
	if parsedAPI.Scheme != "https" && !(parsedAPI.Scheme == "http" && isLoopback(parsedAPI.Hostname())) {
		return config{}, errors.New("TERNAL_API_URL must use HTTPS outside loopback development")
	}
	pigeons, err := findPigeons()
	if err != nil {
		return config{}, err
	}
	sshUser := envOr("TERNAL_AGENT_SSH_USER", "root")
	if !validLocalUser(sshUser) {
		return config{}, errors.New("invalid SSH user")
	}
	return config{
		APIURL: apiURL, Pigeons: pigeons, DeviceKey: key,
		IdentityFile: identityFile, AuthorizedKeysPath: os.Getenv("TERNAL_AGENT_AUTHORIZED_KEYS_PATH"),
		SSHUser: sshUser, SSHPort: sshPort,
		RelayURLs: parseList(os.Getenv("TERNAL_AGENT_RELAY_URLS")), ExtraRelayURLs: parseList(os.Getenv("TERNAL_AGENT_EXTRA_RELAY_URLS")),
		HeartbeatEvery: heartbeatEvery, RestartBackoff: restartBackoff,
		StatusFile:             envOr("TERNAL_AGENT_STATUS_FILE", filepath.Join(configHome, "ternal", "agent-status.json")),
		ManufacturingTokenFile: os.Getenv("TERNAL_MANUFACTURING_TOKEN_FILE"),
	}, nil
}

func readEnrollmentToken(path string) (string, error) {
	if path == "" {
		return "", errors.New("TERNAL_MANUFACTURING_TOKEN_FILE is required for enrollment")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 4096 {
		return "", errors.New("invalid manufacturing token file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("invalid manufacturing token")
	}
	return token, nil
}

func enroll(ctx context.Context, cfg config, serial, token, fingerprint string) error {
	if token == "" || !validFingerprint(fingerprint) {
		return errors.New("invalid enrollment arguments")
	}
	private, err := deviceauth.LoadPrivate(cfg.DeviceKey)
	if err != nil {
		return fmt.Errorf("load device key: %w", err)
	}
	endpointID, err := roostEndpointID(cfg)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"serial": serial, "token": token, "device_public_key": deviceauth.PublicKey(private),
		"endpoint_id": endpointID, "ssh_host_key_fingerprint": fingerprint,
		"ssh_user": cfg.SSHUser, "ssh_port": cfg.SSHPort,
	}
	var response enrollmentResponse
	if err := requestJSON(ctx, cfg.APIURL, http.MethodPost, "/manufacturing/enroll", payload, nil, &response); err != nil {
		return err
	}
	if response.SerialNumber == "" {
		response.SerialNumber = serial
	}
	if err := deviceauth.WriteIdentity(cfg.IdentityFile, deviceauth.Identity{Serial: response.SerialNumber, HostKeyFingerprint: fingerprint}); err != nil {
		return err
	}
	fmt.Printf("device\t%s\t%s\t%s\n", response.ID, response.HostID, response.SerialNumber)
	return nil
}

func heartbeat(ctx context.Context, cfg config, status string) error {
	private, identity, endpointID, err := loadDevice(cfg)
	if err != nil {
		return err
	}
	discovery := &deviceauth.Discovery{DirectAddresses: parseList(os.Getenv("TERNAL_DIRECT_ADDRESSES")), RelayURLs: append(append([]string{}, cfg.RelayURLs...), cfg.ExtraRelayURLs...)}
	timestamp := time.Now().Unix()
	payload := deviceauth.HeartbeatPayload(identity.Serial, endpointID, identity.HostKeyFingerprint, timestamp, status, discovery)
	body := map[string]any{
		"serial": identity.Serial, "endpoint_id": endpointID, "ssh_host_key_fingerprint": identity.HostKeyFingerprint,
		"timestamp": timestamp, "service_status": status, "discovery": discovery, "signature": deviceauth.Sign(private, payload),
	}
	return requestJSON(ctx, cfg.APIURL, http.MethodPost, "/agents/heartbeat", body, nil, nil)
}

// purgeLegacyAuthorizedKeys removes lines that carry no expiry-time. A
// pre-hardening snapshot would otherwise keep keys valid forever whenever
// synchronization fails, because the agent replaces the file wholesale and
// never rewrites the old lines. Returns true when it changed the file.
func purgeLegacyAuthorizedKeys(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	kept := make([]string, 0, 8)
	removed := false
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		option, _, found := strings.Cut(strings.TrimSpace(line), " ")
		if !found || !validExpiryOption(option) {
			removed = true
			continue
		}
		kept = append(kept, line)
	}
	if !removed {
		return false, nil
	}
	body := ""
	if len(kept) > 0 {
		body = strings.Join(kept, "\n") + "\n"
	}
	if err := atomicWrite(path, []byte(body), 0600); err != nil {
		return false, err
	}
	return true, nil
}

func syncAuthorizedKeys(ctx context.Context, cfg config, path string) error {
	return syncAuthorizedKeysMode(ctx, cfg, path, false)
}

func syncAuthorizedKeysMode(ctx context.Context, cfg config, path string, wait bool) error {
	if path == "" {
		return errors.New("TERNAL_AGENT_AUTHORIZED_KEYS_PATH is required")
	}
	unlock, err := acquireSyncLock(path)
	if err != nil {
		return err
	}
	defer unlock()
	// Drop lines left by a pre-hardening install before fetching: if this
	// cycle fails, those keys must not survive without a deadline.
	if _, err := purgeLegacyAuthorizedKeys(path); err != nil {
		return err
	}
	private, identity, endpointID, err := loadDevice(cfg)
	if err != nil {
		return err
	}
	statePath := path + ".ternal-state"
	current, err := readAuthorizedKeysState(statePath)
	if err != nil {
		return err
	}
	timestamp := time.Now().Unix()
	payload := deviceauth.AuthorizedKeysPayload(identity.Serial, endpointID, identity.HostKeyFingerprint, timestamp, cfg.SSHUser)
	headers := signedHeaders(identity, endpointID, timestamp, deviceauth.Sign(private, payload))
	endpoint := "/agents/authorized-keys?ssh_user=" + url.QueryEscape(cfg.SSHUser)
	if wait && current != nil && current.Generation >= 0 {
		endpoint += "&wait=1&after_generation=" + strconv.FormatInt(current.Generation, 10)
	}
	response, err := request(ctx, cfg.APIURL, http.MethodPost, endpoint, nil, headers)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	// Read one byte past the server-published budget so an oversized
	// snapshot is an explicit error, never a silent truncation.
	body, err := io.ReadAll(io.LimitReader(response.Body, authorizedKeysMaxBytes+1))
	if err != nil {
		return err
	}
	if len(body) > authorizedKeysMaxBytes {
		return fmt.Errorf("authorized_keys snapshot exceeds %d-byte budget", authorizedKeysMaxBytes)
	}
	digest := sha256.Sum256(body)
	digestHex := hex.EncodeToString(digest[:])
	if response.Header.Get("X-Ternal-Authorized-Keys-Sha256") != digestHex {
		return errors.New("authorized_keys digest mismatch")
	}
	generation, err := strconv.ParseInt(response.Header.Get("X-Ternal-Authorized-Keys-Generation"), 10, 64)
	if err != nil || generation < 0 {
		return errors.New("invalid authorized_keys generation")
	}
	if err := validateAuthorizedKeys(body); err != nil {
		return err
	}
	if current != nil && (generation < current.Generation || (generation == current.Generation && digestHex != current.SHA256)) {
		return errors.New("authorized_keys snapshot rollback or equivocation rejected")
	}
	if err := atomicWrite(path, body, 0600); err != nil {
		return err
	}
	if err := ensureUserOwned(path, cfg.SSHUser); err != nil {
		return err
	}
	state, err := json.Marshal(authorizedKeysState{Generation: generation, SHA256: digestHex})
	if err != nil {
		return err
	}
	if err := atomicWrite(statePath, append(state, '\n'), 0600); err != nil {
		return err
	}
	if err := ensureUserOwned(statePath, cfg.SSHUser); err != nil {
		return err
	}
	ackTime := time.Now().Unix()
	ackPayload := deviceauth.AuthorizedKeysAckPayload(identity.Serial, endpointID, identity.HostKeyFingerprint, ackTime, cfg.SSHUser, generation, digestHex)
	ackHeaders := signedHeaders(identity, endpointID, ackTime, deviceauth.Sign(private, ackPayload))
	ack := map[string]any{"ssh_user": cfg.SSHUser, "generation": generation, "sha256": digestHex}
	return requestJSON(ctx, cfg.APIURL, http.MethodPost, "/agents/authorized-keys/ack", ack, ackHeaders, nil)
}

func readAuthorizedKeysState(path string) (*authorizedKeysState, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state authorizedKeysState
	if err := json.Unmarshal(data, &state); err != nil || state.Generation < 1 || len(state.SHA256) != 64 {
		return nil, errors.New("invalid authorized_keys synchronization state")
	}
	return &state, nil
}

const childShutdownGrace = 5 * time.Second

// stopChild asks the roost to close its router before forcibly terminating it.
// exit is owned by the sole child.Wait goroutine and is consumed exactly once.
func stopChild(child *exec.Cmd, exit <-chan error, grace time.Duration) error {
	if child.Process == nil {
		return nil
	}
	_ = child.Process.Signal(os.Interrupt)
	select {
	case err := <-exit:
		return err
	case <-time.After(grace):
		_ = child.Process.Kill()
		return <-exit
	}
}

func supervise(parent context.Context, cfg config) error {
	ctx, stop := signal.NotifyContext(parent, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	endpointID, err := roostEndpointID(cfg)
	if err != nil {
		return err
	}
	if err := heartbeat(ctx, cfg, "starting"); isUnauthorized(err) {
		_ = writeStatus(cfg.StatusFile, runtimeStatus{Service: "revoked", EndpointID: endpointID, Child: "stopped", LastError: "device authorization revoked", UpdatedAt: time.Now().Unix()})
		return err
	}
	for {
		keyDir, err := roostKeyDir()
		if err != nil {
			return err
		}
		args := append(roostArgs(cfg), "--key-dir", keyDir, "--expected-id", endpointID)
		child := exec.Command(cfg.Pigeons, args...)
		child.Stdout, child.Stderr = os.Stderr, os.Stderr
		if err := child.Start(); err != nil {
			return err
		}
		_ = writeStatus(cfg.StatusFile, runtimeStatus{Service: "starting", EndpointID: endpointID, Child: "running", UpdatedAt: time.Now().Unix()})
		exit := make(chan error, 1)
		go func() { exit <- child.Wait() }()
		ticker := time.NewTicker(cfg.HeartbeatEvery)
		if err := syncControlPlane(ctx, cfg, "healthy"); isUnauthorized(err) {
			ticker.Stop()
			_ = stopChild(child, exit, childShutdownGrace)
			_ = writeStatus(cfg.StatusFile, runtimeStatus{Service: "revoked", EndpointID: endpointID, Child: "stopped", LastError: "device authorization revoked", UpdatedAt: time.Now().Unix()})
			return err
		}
		watchCtx, cancelWatch := context.WithCancel(ctx)
		if cfg.AuthorizedKeysPath != "" {
			go func() {
				for {
					if watchCtx.Err() != nil {
						return
					}
					if err := syncAuthorizedKeysMode(watchCtx, cfg, cfg.AuthorizedKeysPath, true); err != nil {
						if isUnauthorized(err) || watchCtx.Err() != nil {
							return
						}
						select {
						case <-watchCtx.Done():
							return
						case <-time.After(cfg.RestartBackoff):
						}
					}
				}
			}()
		}
		for {
			select {
			case <-ctx.Done():
				cancelWatch()
				ticker.Stop()
				_ = stopChild(child, exit, childShutdownGrace)
				_ = writeStatus(cfg.StatusFile, runtimeStatus{Service: "stopped", EndpointID: endpointID, Child: "stopped", UpdatedAt: time.Now().Unix()})
				return nil
			case childErr := <-exit:
				cancelWatch()
				ticker.Stop()
				_ = writeStatus(cfg.StatusFile, runtimeStatus{Service: "degraded", EndpointID: endpointID, Child: "exited", LastError: exitLabel(childErr), UpdatedAt: time.Now().Unix()})
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(cfg.RestartBackoff):
				}
				goto restart
			case <-ticker.C:
				heartbeatErr := syncControlPlane(ctx, cfg, "healthy")
				if isUnauthorized(heartbeatErr) {
					cancelWatch()
					ticker.Stop()
					_ = stopChild(child, exit, childShutdownGrace)
					_ = writeStatus(cfg.StatusFile, runtimeStatus{Service: "revoked", EndpointID: endpointID, Child: "stopped", LastError: "device authorization revoked", UpdatedAt: time.Now().Unix()})
					return heartbeatErr
				}
				state := runtimeStatus{Service: "healthy", EndpointID: endpointID, Child: "running", UpdatedAt: time.Now().Unix()}
				if heartbeatErr != nil {
					state.Service, state.LastError = "degraded", "control-plane synchronization failed"
				}
				_ = writeStatus(cfg.StatusFile, state)
			}
		}
	restart:
	}
}

func syncControlPlane(ctx context.Context, cfg config, status string) error {
	heartbeatErr := heartbeat(ctx, cfg, status)
	if cfg.AuthorizedKeysPath == "" {
		return heartbeatErr
	}
	syncErr := syncAuthorizedKeys(ctx, cfg, cfg.AuthorizedKeysPath)
	if isUnauthorized(syncErr) || heartbeatErr == nil {
		return syncErr
	}
	return heartbeatErr
}

func loadDevice(cfg config) (ed25519.PrivateKey, deviceauth.Identity, string, error) {
	private, err := deviceauth.LoadPrivate(cfg.DeviceKey)
	if err != nil {
		return nil, deviceauth.Identity{}, "", err
	}
	identity, err := deviceauth.ReadIdentity(cfg.IdentityFile)
	if err != nil {
		return nil, identity, "", err
	}
	endpointID, err := roostEndpointID(cfg)
	return private, identity, endpointID, err
}

var (
	endpointIDCacheMu sync.Mutex
	endpointIDCache   = map[string]string{}
)

func roostEndpointID(cfg config) (string, error) {
	// ponytail: local key read, 30s is generous; cache is keyed by helper
	// path since the identity is immutable for a given key directory.
	endpointIDCacheMu.Lock()
	if id, ok := endpointIDCache[cfg.Pigeons]; ok {
		endpointIDCacheMu.Unlock()
		return id, nil
	}
	endpointIDCacheMu.Unlock()
	keyDir, err := roostKeyDir()
	if err != nil {
		return "", err
	}
	_, id, err := transportidentity.Load(keyDir)
	if err != nil {
		return "", fmt.Errorf("read persistent roost identity: %w", err)
	}
	endpointIDCacheMu.Lock()
	endpointIDCache[cfg.Pigeons] = id
	endpointIDCacheMu.Unlock()
	return id, nil
}

func roostKeyDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(home) {
		return "", errors.New("home directory is not absolute")
	}
	return filepath.Join(home, ".ssh"), nil
}

func roostArgs(cfg config) []string {
	args := []string{"roost", "--ssh-port", strconv.Itoa(int(cfg.SSHPort))}
	for _, value := range cfg.RelayURLs {
		args = append(args, "--relay-url", value)
	}
	for _, value := range cfg.ExtraRelayURLs {
		args = append(args, "--relay-url", value)
	}
	return args
}

func signedHeaders(identity deviceauth.Identity, endpointID string, timestamp int64, signature string) http.Header {
	headers := make(http.Header)
	headers.Set("X-Ternal-Device-Serial", identity.Serial)
	headers.Set("X-Ternal-Device-Endpoint-Id", endpointID)
	headers.Set("X-Ternal-Device-Ssh-Host-Key-Fingerprint", identity.HostKeyFingerprint)
	headers.Set("X-Ternal-Device-Timestamp", strconv.FormatInt(timestamp, 10))
	headers.Set("X-Ternal-Device-Signature", signature)
	return headers
}

func requestJSON(ctx context.Context, base, method, path string, body any, headers http.Header, destination any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	response, err := request(ctx, base, method, path, reader, headers)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if destination == nil || response.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(destination); err != nil {
		return errors.New("invalid API response")
	}
	return nil
}

func request(ctx context.Context, base, method, path string, body io.Reader, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, values := range headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("redirect rejected") }}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		response.Body.Close()
		return nil, &apiStatusError{Code: response.StatusCode}
	}
	return response, nil
}

type apiStatusError struct{ Code int }

func (e *apiStatusError) Error() string { return fmt.Sprintf("API returned HTTP %d", e.Code) }

func isUnauthorized(err error) bool {
	var status *apiStatusError
	return errors.As(err, &status) && status.Code == http.StatusUnauthorized
}

func validateAuthorizedKeys(body []byte) error {
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		// Every installed line must carry an sshd-enforced expiry so a grant
		// stops authenticating on time even when this agent is dead. The
		// timestamp is authority-checked by sshd, not here.
		option, remainder, found := strings.Cut(strings.TrimSpace(line), " ")
		if !found || !validExpiryOption(option) {
			return errors.New("server returned authorized_keys line without expiry-time")
		}
		key, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(remainder))
		if err != nil || len(bytes.TrimSpace(rest)) != 0 || key == nil {
			return errors.New("server returned invalid authorized_keys content")
		}
	}
	return nil
}

func validExpiryOption(option string) bool {
	ts, found := strings.CutPrefix(option, "expiry-time=\"")
	if !found || !strings.HasSuffix(ts, "\"") {
		return false
	}
	ts = strings.TrimSuffix(ts, "\"")
	// The server always emits the UTC-suffixed form; accept only that, so a
	// local-time value (which sshd would read in the device's zone) cannot
	// pass validation.
	if len(ts) != 15 || !strings.HasSuffix(ts, "Z") {
		return false
	}
	_, err := time.Parse("20060102150405", strings.TrimSuffix(ts, "Z"))
	return err == nil
}

// ensureUserOwned gives username ownership of path, plus its parent dir when
// the agent created it root-owned, so sshd StrictModes keeps accepting the
// key file. No-op unless this process runs as root. Callers pass the SSH
// account the file authenticates, never a fixed uid.
func ensureUserOwned(path, username string) error {
	if username == "" || os.Geteuid() != 0 {
		return nil
	}
	u, err := user.Lookup(username)
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return err
	}
	if err := os.Chown(path, uid, gid); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if rootOwned(dir) {
		if err := os.Chown(dir, uid, gid); err != nil {
			return err
		}
	}
	if !fileOwnedBy(path, uid, gid) {
		return fmt.Errorf("ownership of %s could not be established", path)
	}
	return nil
}

func atomicWrite(path string, body []byte, mode os.FileMode) error {
	// Single durable implementation lives in deviceauth; this wrapper keeps
	// existing call sites (keys, state, status) on the same path.
	return deviceauth.AtomicWriteFile(path, body, mode)
}
func writeStatus(path string, status runtimeStatus) error {
	data, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(path, append(data, '\n'), 0600)
}

// pigeonsFileName resolves the platform-appropriate transport binary name;
// the Windows bundle ships pigeons.exe.
func pigeonsFileName(goos string) string {
	if goos == "windows" {
		return "pigeons.exe"
	}
	return "pigeons"
}

// isExecutableFile reports regular files the platform can run. Exec bits
// are meaningless on Windows, where every regular file is executable.
func isExecutableFile(goos string, info os.FileInfo) bool {
	if !info.Mode().IsRegular() {
		return false
	}
	if goos == "windows" {
		return true
	}
	return info.Mode()&0111 != 0
}

func findPigeons() (string, error) {
	name := pigeonsFileName(runtime.GOOS)
	if configured := os.Getenv("TERNAL_TRANSPORT_BIN"); configured != "" {
		if filepath.IsAbs(configured) {
			if info, err := os.Stat(configured); err == nil && isExecutableFile(runtime.GOOS, info) {
				return configured, nil
			}
		}
		return "", errors.New("configured pigeons binary is not executable")
	}
	if executable, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(executable), name)
		if info, err := os.Stat(candidate); err == nil && isExecutableFile(runtime.GOOS, info) {
			return candidate, nil
		}
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", errors.New("pigeons binary not found")
	}
	return path, nil
}

func parsePositiveDuration(key string, fallback time.Duration) (time.Duration, error) {
	value := os.Getenv(key)
	if value == "" {
		return fallback, nil
	}
	seconds, err := strconv.ParseUint(value, 10, 32)
	if err != nil || seconds == 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return time.Duration(seconds) * time.Second, nil
}

func parsePort(value string) (uint16, error) {
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return 0, errors.New("invalid SSH port")
	}
	return uint16(port), nil
}

func parseList(value string) []string {
	var result []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			result = append(result, item)
		}
	}
	return result
}

func validEndpointID(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validFingerprint(value string) bool {
	return strings.HasPrefix(value, "SHA256:") && len(value) >= 47 && len(value) <= 51 && !strings.ContainsAny(value, " \t\r\n")
}

func validLocalUser(value string) bool {
	if value == "" || len(value) > 32 || value[0] == '-' {
		return false
	}
	for _, ch := range value {
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func isLoopback(host string) bool { return host == "localhost" || host == "127.0.0.1" || host == "::1" }

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func exitLabel(err error) string {
	if err == nil {
		return "exit-0"
	}
	return "child-exited"
}
