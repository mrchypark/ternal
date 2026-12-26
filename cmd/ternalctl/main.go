package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/mrchypark/ternal/internal/core"
	"github.com/mrchypark/ternal/internal/transportidentity"
	"golang.org/x/crypto/ssh"
)

const (
	defaultAPIURL = "http://127.0.0.1:3000"
)

type Session struct {
	Cookie      string `json:"cookie"`
	CSRFToken   string `json:"csrf_token"`
	BearerToken string `json:"-"`
	ExpiresAt   int64  `json:"expires_at"`
	APIURL      string `json:"api_url"`
}

type Host struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	EndpointID string            `json:"endpoint_id"`
	SSHUser    string            `json:"ssh_user"`
	Tags       map[string]string `json:"tags"`
	SSHPort    uint16            `json:"ssh_port"`
	Status     string            `json:"status"`
}

type SshCommand struct {
	Program string   `json:"program"`
	Args    []string `json:"args"`
}

func main() {
	args, serverOverride, err := parseGlobalFlags(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		printUsage()
		os.Exit(1)
	}
	if len(args) < 1 {
		printUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "-h", "--help":
		printUsage()
		return
	case "help":
		if len(args) < 2 {
			printUsage()
			return
		}
		if !printCommandUsage(args[1]) {
			fmt.Fprintf(os.Stderr, "unknown command: %s\n", args[1])
			printUsage()
			os.Exit(1)
		}
		return
	}
	if wantsSubcommandHelp(args[1:]) {
		if !printCommandUsage(args[0]) {
			fmt.Fprintf(os.Stderr, "unknown command: %s\n", args[0])
			printUsage()
			os.Exit(1)
		}
		return
	}
	if args[0] == "transport-identity" {
		id, err := transportIdentity(args[1:])
		if err != nil {
			fmt.Fprintf(os.Stderr, "transport-identity: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(id)
		return
	}
	if args[0] == "transport-proxy" {
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: ternalctl transport-proxy ENDPOINT [route-args...]")
			os.Exit(1)
		}
		if err := transportProxy(args[1], args[2:]); err != nil {
			var signalErr proxySignalError
			if errors.As(err, &signalErr) {
				os.Exit(int(signalErr))
			}
			if exitErr, ok := err.(*exec.ExitError); ok {
				os.Exit(exitErr.ExitCode())
			}
			fmt.Fprintf(os.Stderr, "transport-proxy: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if args[0] == "prepare-members" {
		if len(args) != 2 {
			fmt.Fprintf(os.Stderr, "usage: ternalctl prepare-members <cluster-id>\n")
			os.Exit(1)
		}
		if err := prepareMembers(args[1], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "prepare-members: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if serverOverride != "" {
		_ = os.Setenv("TERNAL_API_URL", serverOverride)
	}
	apiURL := getEnv("TERNAL_API_URL", defaultAPIURL)
	if err := validateAPIURL(apiURL); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	client, err := newHTTPClient(apiURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	switch args[0] {
	case "login":
		cmdLogin(client, apiURL)
	case "logout":
		cmdLogout(client, apiURL)
	case "whoami":
		cmdWhoami(client, apiURL)
	case "hosts":
		cmdHosts(client, apiURL)
	case "ssh":
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "usage: ternalctl ssh <host>\n")
			os.Exit(1)
		}
		cmdSSH(client, apiURL, args[1])
	case "ssh-config":
		cmdSSHConfig(client, apiURL)
	case "submit-key":
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "usage: ternalctl submit-key <path>\n")
			os.Exit(1)
		}
		cmdSubmitKey(client, apiURL, args[1])
	case "endpoint":
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "usage: ternalctl endpoint <host>\n")
			os.Exit(1)
		}
		cmdEndpoint(client, apiURL, args[1])
	case "proxy":
		if len(args) < 3 {
			fmt.Fprintf(os.Stderr, "usage: ternalctl proxy <host> <endpoint:port> [route-args...]\n")
			os.Exit(1)
		}
		cmdProxy(client, apiURL, args[1], args[2], args[3:])
	case "known-host-key":
		if len(args) != 6 {
			fmt.Fprintf(os.Stderr, "usage: ternalctl known-host-key <fingerprint> <invocation> <actual-fingerprint> <key-type> <key>\n")
			os.Exit(1)
		}
		if err := writeKnownHostKey(os.Stdout, args[1], args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "host key rejected: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", args[0])
		printUsage()
		os.Exit(1)
	}
}

func parseGlobalFlags(args []string) ([]string, string, error) {
	var server string
	i := 0
	for i < len(args) {
		switch {
		case args[i] == "--server":
			if i+1 >= len(args) || args[i+1] == "" {
				return nil, "", errors.New("--server requires a URL argument")
			}
			server = args[i+1]
			i += 2
		case strings.HasPrefix(args[i], "--server="):
			val := strings.TrimPrefix(args[i], "--server=")
			if val == "" {
				return nil, "", errors.New("--server requires a URL argument")
			}
			server = val
			i++
		default:
			return args[i:], server, nil
		}
	}
	return nil, server, nil
}

func transportIdentity(args []string) (string, error) {
	var keyDir string
	var err error
	switch {
	case len(args) == 0:
		keyDir, err = homeSSHKeyDir()
	case len(args) == 2 && args[0] == "--key-dir" && args[1] != "":
		keyDir = args[1]
	default:
		return "", errors.New("usage: ternalctl transport-identity [--key-dir DIR]")
	}
	if err != nil {
		return "", err
	}
	_, id, err := transportidentity.Load(keyDir)
	return id, err
}

type proxySignalError int

func (e proxySignalError) Error() string { return fmt.Sprintf("interrupted: exit %d", e) }

func transportProxy(endpoint string, routes []string) error {
	if len(routes) == 0 {
		return core.ErrMissingRoute
	}
	if err := core.ValidateProxyInvocation("transport", endpoint+":22", routes); err != nil {
		return err
	}
	keyDir, err := homeSSHKeyDir()
	if err != nil {
		return err
	}
	_, id, err := transportidentity.Load(keyDir)
	if err != nil {
		return err
	}
	transport := findPigeons()
	if transport == "" {
		return errors.New("transport binary not found")
	}
	args := append([]string{"fly", endpoint, "--key-dir", keyDir, "--expected-id", id}, routes...)
	return runProxyTransport(transport, args)
}

func runProxyTransport(transport string, args []string) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.Signal(1))
	defer signal.Stop(signals)
	go func() {
		select {
		case sig := <-signals:
			code := 143
			if sig == os.Interrupt {
				code = 130
			} else if sig == syscall.Signal(1) {
				code = 129
			}
			cancel(proxySignalError(code))
		case <-ctx.Done():
		}
	}()
	cmd := exec.CommandContext(ctx, transport, args...)
	// Let OpenSSH clean up its ProxyCommand before the kill fallback.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

type devHeadersTransport struct {
	base http.RoundTripper
}

func (t devHeadersTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header = req.Header.Clone()
	clone.Header.Set("X-Ternal-User", getEnv("TERNAL_USER", "local-admin"))
	clone.Header.Set("X-Ternal-Groups", getEnv("TERNAL_GROUPS", "ternal-admins"))
	if clone.Method != http.MethodGet && clone.Method != http.MethodHead && clone.Method != http.MethodOptions {
		clone.Header.Set("X-CSRF-Token", "dev-csrf")
	}
	return t.base.RoundTrip(clone)
}

func newHTTPClient(apiURL string) (*http.Client, error) {
	transport := http.DefaultTransport
	if os.Getenv("TERNAL_DEV_HEADERS") == "1" {
		if !developmentHeadersAllowed(apiURL) {
			return nil, fmt.Errorf("TERNAL_DEV_HEADERS requires a loopback API URL")
		}
		transport = devHeadersTransport{base: transport}
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: transport}, nil
}

func developmentHeadersAllowed(apiURL string) bool {
	parsed, err := url.Parse(apiURL)
	return err == nil && os.Getenv("TERNAL_DEV_HEADERS") == "1" && isLoopbackHost(parsed.Hostname())
}

func wantsSubcommandHelp(args []string) bool {
	if len(args) == 0 {
		return false
	}
	return args[0] == "-h" || args[0] == "--help"
}

func printCommandUsage(cmd string) bool {
	switch cmd {
	case "login":
		fmt.Println("usage: ternalctl login")
		fmt.Println("")
		fmt.Println("Authenticate with Ternal via the OIDC device authorization flow and save the session locally.")
		fmt.Println("")
		fmt.Println("environment:")
		fmt.Printf("  TERNAL_API_URL  Ternal API base URL (default %s)\n", defaultAPIURL)
		fmt.Println("")
		fmt.Println("example:")
		fmt.Println("  TERNAL_API_URL=https://ternal.example.com ternalctl login")
	case "logout":
		fmt.Println("usage: ternalctl logout")
		fmt.Println("")
		fmt.Println("Revoke the active Ternal session on the server and remove local session state.")
		fmt.Println("")
		fmt.Println("environment:")
		fmt.Printf("  TERNAL_API_URL  Ternal API base URL (default %s)\n", defaultAPIURL)
	case "whoami":
		fmt.Println("usage: ternalctl whoami")
		fmt.Println("")
		fmt.Println("Show the currently authenticated user, groups, and registered SSH keys.")
		fmt.Println("")
		fmt.Println("environment:")
		fmt.Printf("  TERNAL_API_URL  Ternal API base URL (default %s)\n", defaultAPIURL)
	case "hosts":
		fmt.Println("usage: ternalctl hosts")
		fmt.Println("")
		fmt.Println("List hosts accessible to the authenticated user.")
		fmt.Println("")
		fmt.Println("environment:")
		fmt.Printf("  TERNAL_API_URL  Ternal API base URL (default %s)\n", defaultAPIURL)
	case "ssh":
		fmt.Println("usage: ternalctl ssh <host>")
		fmt.Println("")
		fmt.Println("Request a short-lived SSH relay grant and open an interactive SSH session to <host>.")
		fmt.Println("")
		fmt.Println("environment:")
		fmt.Printf("  TERNAL_API_URL        Ternal API base URL (default %s)\n", defaultAPIURL)
		fmt.Println("  TERNAL_TRANSPORT_BIN  Path to the pigeons transport binary")
	case "ssh-config":
		fmt.Println("usage: ternalctl ssh-config")
		fmt.Println("")
		fmt.Println("Print an OpenSSH client configuration snippet for accessible Ternal hosts.")
		fmt.Println("")
		fmt.Println("environment:")
		fmt.Printf("  TERNAL_API_URL  Ternal API base URL (default %s)\n", defaultAPIURL)
	case "submit-key":
		fmt.Println("usage: ternalctl submit-key <path>")
		fmt.Println("")
		fmt.Println("Register an SSH public key (.pub) with Ternal and wait for approval if required.")
		fmt.Println("")
		fmt.Println("example:")
		fmt.Println("  ternalctl submit-key ~/.ssh/id_ed25519.pub")
		fmt.Println("")
		fmt.Println("environment:")
		fmt.Printf("  TERNAL_API_URL  Ternal API base URL (default %s)\n", defaultAPIURL)
	case "endpoint":
		fmt.Println("usage: ternalctl endpoint <host>")
		fmt.Println("")
		fmt.Println("Show endpoint discovery metadata for <host> (requires an active session from 'ternalctl login').")
		fmt.Println("")
		fmt.Println("environment:")
		fmt.Printf("  TERNAL_API_URL  Ternal API base URL (default %s)\n", defaultAPIURL)
	case "proxy":
		fmt.Println("usage: ternalctl proxy <host> <endpoint:port> [route-args...]")
		fmt.Println("")
		fmt.Println("Internal OpenSSH ProxyCommand handler that acquires a relay grant and launches pigeons.")
	case "known-host-key":
		fmt.Println("usage: ternalctl known-host-key <fingerprint> <invocation> <actual-fingerprint> <key-type> <key>")
		fmt.Println("")
		fmt.Println("Internal OpenSSH KnownHostsCommand handler that verifies the host key fingerprint.")
	case "transport-identity":
		fmt.Println("usage: ternalctl transport-identity [--key-dir DIR]")
		fmt.Println("")
		fmt.Println("Print the persistent transport endpoint ID derived from the local transport key.")
	case "transport-proxy":
		fmt.Println("usage: ternalctl transport-proxy ENDPOINT [route-args...]")
		fmt.Println("")
		fmt.Println("Internal transport proxy that connects directly to ENDPOINT without requesting an API grant.")
	case "prepare-members":
		fmt.Println("usage: ternalctl prepare-members <cluster-id>")
		fmt.Println("")
		fmt.Println("Derive HA member public keys for <cluster-id> from JSON credentials read on stdin.")
	default:
		return false
	}
	return true
}

func printUsage() {
	fmt.Println("usage: ternalctl [--server URL] <command> [<args>]")
	fmt.Println("")
	fmt.Println("global flags:")
	fmt.Printf("  --server URL       Ternal API base URL (overrides TERNAL_API_URL, default %s)\n", defaultAPIURL)
	fmt.Println("")
	fmt.Println("user commands:")
	fmt.Println("  login              Login via OIDC device flow")
	fmt.Println("  logout             Revoke and clear session")
	fmt.Println("  whoami             Show current user")
	fmt.Println("  hosts              List accessible hosts")
	fmt.Println("  ssh <host>         Connect to host")
	fmt.Println("  ssh-config         Print OpenSSH client config")
	fmt.Println("  submit-key <path>  Register an SSH public key (.pub)")
	fmt.Println("  endpoint <host>    Show endpoint discovery info")
	fmt.Println("  help [command]     Show help for ternalctl or a subcommand")
	fmt.Println("")
	fmt.Println("internal / plumbing commands:")
	fmt.Println("  proxy <host> <endpoint:port> [route-args...]  SSH ProxyCommand handler")
	fmt.Println("  known-host-key <fingerprint> ...              KnownHostsCommand handler")
	fmt.Println("  transport-identity [--key-dir DIR]            Print persistent transport endpoint ID")
	fmt.Println("  transport-proxy ENDPOINT [route-args...]      Connect without requesting a grant")
	fmt.Println("  prepare-members <cluster-id>                  Derive HA member public keys from stdin")
	fmt.Println("")
	fmt.Println("environment:")
	fmt.Printf("  TERNAL_API_URL        Ternal API base URL (default %s)\n", defaultAPIURL)
	fmt.Println("  TERNAL_AUTH_TOKEN     Bearer JWT (skips session login in jwt/OIDC mode)")
	fmt.Println("  TERNAL_TRANSPORT_BIN  Path to the pigeons transport binary")
	fmt.Println("")
	fmt.Println("run 'ternalctl <command> --help' for details on a specific command.")
}

func requireSession(apiURL string) *Session {
	session, err := loadSession()
	if err != nil {
		fmt.Fprintf(os.Stderr, "not logged in (%v); run 'ternalctl login' (TERNAL_API_URL=%s)\n", err, apiURL)
		os.Exit(1)
	}
	return session
}

func cmdLogin(client *http.Client, apiURL string) {
	fmt.Printf("Starting device authorization flow (%s)...\n", apiURL)

	startResp, err := postJSON(client, apiURL+"/auth/device/start", nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		if os.Getenv("TERNAL_API_URL") == "" {
			fmt.Fprintf(os.Stderr, "hint: TERNAL_API_URL is not set (using default %s); set TERNAL_API_URL=https://<your-ternal-host>\n", defaultAPIURL)
		}
		os.Exit(1)
	}

	deviceCode, _ := startResp["device_code"].(string)
	userCode, _ := startResp["user_code"].(string)
	verificationURI, _ := startResp["verification_uri"].(string)
	expiresIn := numberAsInt64(startResp["expires_in"], 600)
	interval := numberAsInt64(startResp["interval"], 5)
	if deviceCode == "" || userCode == "" || verificationURI == "" || expiresIn < 1 || expiresIn > 3600 || interval < 1 || interval > 60 {
		fmt.Fprintln(os.Stderr, "server returned an invalid device authorization response")
		os.Exit(1)
	}
	deadline := time.Now().Add(time.Duration(expiresIn) * time.Second)

	fmt.Printf("Visit: %s\n", verificationURI)
	fmt.Printf("Enter code: %s\n", userCode)
	fmt.Println("Waiting for authorization...")

	for {
		if time.Now().Add(time.Duration(interval) * time.Second).After(deadline) {
			fmt.Fprintln(os.Stderr, "device authorization expired")
			os.Exit(1)
		}
		time.Sleep(time.Duration(interval) * time.Second)

		tokenResp, status, err := postJSONResponse(client, apiURL+"/auth/device/token", map[string]string{
			"device_code": deviceCode,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		if status < 200 || status >= 300 {
			providerError, _ := tokenResp["error"].(string)
			switch providerError {
			case "authorization_pending":
				continue
			case "slow_down":
				if interval <= 55 {
					interval += 5
				}
				continue
			default:
				fmt.Fprintf(os.Stderr, "device authorization failed with HTTP %d\n", status)
				os.Exit(1)
			}
		}

		if sessionCookie, ok := tokenResp["session_cookie"].(string); ok && sessionCookie != "" {
			csrfToken, _ := tokenResp["csrf_token"].(string)
			expiresAt, _ := tokenResp["expires_at"].(float64)
			session := Session{
				Cookie:    sessionCookie,
				CSRFToken: csrfToken,
				ExpiresAt: int64(expiresAt),
			}
			if session.ExpiresAt <= time.Now().Unix() || session.CSRFToken == "" {
				fmt.Fprintln(os.Stderr, "server returned an invalid local session")
				os.Exit(1)
			}
			if err := saveSession(&session); err != nil {
				fmt.Fprintf(os.Stderr, "error saving session: %v\n", err)
				os.Exit(1)
			}
			fmt.Println("Login successful!")
			return
		}

	}
}

func numberAsInt64(value any, fallback int64) int64 {
	if number, ok := value.(float64); ok && number == float64(int64(number)) {
		return int64(number)
	}
	return fallback
}

func cmdLogout(client *http.Client, apiURL string) {
	if err := logout(client, apiURL); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Logged out.")
}

func logout(client *http.Client, apiURL string) error {
	session, persistent, err := loadSessionForLogout()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	req, err := http.NewRequest(http.MethodPost, apiURL+"/auth/logout", nil)
	if err != nil {
		return err
	}
	addSession(req, session)
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("logout returned HTTP %d", resp.StatusCode)
	}
	if persistent {
		return removeSession()
	}
	return nil
}

func cmdWhoami(client *http.Client, apiURL string) {
	session := requireSession(apiURL)

	req, _ := http.NewRequest("GET", apiURL+"/auth/session", nil)
	addSession(req, session)
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "API returned HTTP %d\n", resp.StatusCode)
		os.Exit(1)
	}

	var result map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&result)

	if authenticated, ok := result["authenticated"].(bool); ok && authenticated {
		if user, ok := result["user"].(map[string]interface{}); ok {
			fmt.Printf("User: %s\n", user["sub"])
			if groups, ok := user["groups"].([]interface{}); ok {
				fmt.Printf("Groups: %v\n", groups)
			}
		}
	} else {
		fmt.Println("Not authenticated")
	}
}

func cmdHosts(client *http.Client, apiURL string) {
	session := requireSession(apiURL)

	req, _ := http.NewRequest("GET", apiURL+"/hosts", nil)
	addSession(req, session)
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "API returned HTTP %d\n", resp.StatusCode)
		os.Exit(1)
	}

	var hosts []Host
	json.NewDecoder(resp.Body).Decode(&hosts)

	for _, h := range hosts {
		fmt.Printf("%-20s %s\n", h.Name, h.Status)
	}
}

func cmdSSH(client *http.Client, apiURL, hostName string) {
	session, err := loadSession()
	if err != nil {
		fmt.Fprintf(os.Stderr, "not logged in\n")
		os.Exit(1)
	}

	hosts, err := listHosts(client, apiURL, session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	var target *Host
	for _, h := range hosts {
		if h.Name == hostName {
			target = &h
			break
		}
	}
	if target == nil {
		fmt.Fprintf(os.Stderr, "host not found: %s\n", hostName)
		os.Exit(1)
	}

	cmdResp, err := postJSON(client, apiURL+"/access/ssh", map[string]string{
		"host_id":  target.ID,
		"ssh_user": target.SSHUser,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	// The agent installs the key on its own cycle; wait for the
	// acknowledgement before ssh connects, or auth races installation.
	grantID, _ := cmdResp["grant_id"].(string)
	if grantID == "" {
		fmt.Fprintf(os.Stderr, "SSH grant was not issued\n")
		os.Exit(1)
	}
	if err := waitForKeyGrant(client, apiURL, session, grantID); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	program, _ := cmdResp["program"].(string)
	args := make([]string, 0)
	if argsRaw, ok := cmdResp["args"].([]interface{}); ok {
		for _, a := range argsRaw {
			args = append(args, fmt.Sprint(a))
		}
	}
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not resolve ternalctl: %v\n", err)
		os.Exit(1)
	}
	for i, arg := range args {
		args[i] = rewriteCTLPath(arg, executable)
	}

	if err := runProxyTransport(program, args); err != nil {
		var signalErr proxySignalError
		if errors.As(err, &signalErr) {
			os.Exit(int(signalErr))
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "ssh failed: %v\n", err)
		os.Exit(1)
	}
}

func cmdSSHConfig(client *http.Client, apiURL string) {
	session := requireSession(apiURL)

	req, _ := http.NewRequest("GET", apiURL+"/access/ssh-config", nil)
	addSession(req, session)
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "API returned HTTP %d\n", resp.StatusCode)
		os.Exit(1)
	}

	var result map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&result)

	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not resolve ternalctl: %v\n", err)
		os.Exit(1)
	}
	if configs, ok := result["configs"].([]interface{}); ok && len(configs) > 0 {
		for _, c := range configs {
			fmt.Println(rewriteCTLPath(fmt.Sprint(c), executable))
			fmt.Println()
		}
	} else {
		fmt.Fprintln(os.Stderr, "No SSH-ready hosts found.")
	}
}

func cmdSubmitKey(client *http.Client, apiURL, keyPath string) {
	requireSession(apiURL)

	keyData, err := os.ReadFile(keyPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error reading key: %v\n", err)
		os.Exit(1)
	}
	trimmed := strings.TrimSpace(string(keyData))
	if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmed)); err != nil {
		fmt.Fprintf(os.Stderr, "error: %s is not a valid OpenSSH public key (refusing to upload private or malformed keys)\n", keyPath)
		os.Exit(1)
	}

	_, err = postJSON(client, apiURL+"/ssh-keys", map[string]string{
		"public_key": trimmed,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Key submitted successfully.")
}

func cmdEndpoint(client *http.Client, apiURL, hostName string) {
	session := requireSession(apiURL)

	hosts, err := listHosts(client, apiURL, session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	var target *Host
	for _, h := range hosts {
		if h.Name == hostName {
			target = &h
			break
		}
	}
	if target == nil {
		fmt.Fprintf(os.Stderr, "host not found: %s\n", hostName)
		os.Exit(1)
	}

	req, _ := http.NewRequest("GET", apiURL+"/access/discovery/"+target.ID, nil)
	addSession(req, session)
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "API returned HTTP %d\n", resp.StatusCode)
		os.Exit(1)
	}

	var discovery map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&discovery)

	fmt.Printf("Host: %s\n", hostName)
	if addrs, ok := discovery["direct_addresses"].([]interface{}); ok {
		fmt.Printf("Direct addresses: %v\n", addrs)
	}
	if relays, ok := discovery["relay_urls"].([]interface{}); ok {
		fmt.Printf("Relay URLs: %v\n", relays)
	}
}

func cmdProxy(client *http.Client, apiURL, hostRef, endpointPort string, routeArgs []string) {
	session, err := loadSession()
	if err != nil && !developmentHeadersAllowed(apiURL) {
		fmt.Fprintf(os.Stderr, "not logged in\n")
		os.Exit(1)
	}

	if err := validateProxyInvocation(hostRef, endpointPort, routeArgs); err != nil {
		fmt.Fprintf(os.Stderr, "invalid proxy invocation: %v\n", err)
		os.Exit(1)
	}
	// An exported ssh-config starts here without a prior `ternalctl ssh`, so
	// acquire the host/account SSH key grant first and wait until the agent
	// installs it; otherwise the transport would open with no authorized key.
	proxyHost, err := getProxyHost(client, apiURL, session, hostRef)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	sshResp, err := postJSON(client, apiURL+"/access/ssh", map[string]string{
		"host_id":  hostRef,
		"ssh_user": proxyHost.SSHUser,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	grantID, _ := sshResp["grant_id"].(string)
	if grantID == "" {
		fmt.Fprintf(os.Stderr, "SSH grant was not issued\n")
		os.Exit(1)
	}
	if err := waitForKeyGrant(client, apiURL, session, grantID); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	pigeonsPath := findPigeons()
	if pigeonsPath == "" {
		fmt.Fprintf(os.Stderr, "pigeons binary not found\n")
		os.Exit(1)
	}
	keyDir, err := homeSSHKeyDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not read persistent pigeons identity: %v\n", err)
		os.Exit(1)
	}
	_, clientEndpointID, err := transportidentity.Load(keyDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not read persistent pigeons identity: %v\n", err)
		os.Exit(1)
	}
	grantResp, err := postJSON(client, apiURL+"/access/relay-grants", map[string]interface{}{
		"host_id":            hostRef,
		"client_endpoint_id": clientEndpointID,
		"ssh_user":           proxyHost.SSHUser,
		"ttl":                300,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	_ = grantResp

	parts := strings.SplitN(endpointPort, ":", 2)
	endpointID := parts[0]
	port := "22"
	if len(parts) > 1 {
		port = parts[1]
	}

	args := []string{"fly", endpointID, "--key-dir", keyDir, "--expected-id", clientEndpointID}
	args = append(args, routeArgs...)

	_ = port
	if err := runProxyTransport(pigeonsPath, args); err != nil {
		var signalErr proxySignalError
		if errors.As(err, &signalErr) {
			os.Exit(int(signalErr))
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "pigeons failed: %v\n", err)
		os.Exit(1)
	}
}

func writeKnownHostKey(w io.Writer, expected string, args []string) error {
	if len(args) != 4 {
		return fmt.Errorf("expected four OpenSSH arguments")
	}
	invocation, actual, keyType, keyData := args[0], args[1], args[2], args[3]
	if invocation == "ORDER" && actual == "NONE" && keyType == "NONE" && keyData == "NONE" {
		return nil
	}
	if invocation != "HOSTNAME" {
		return fmt.Errorf("unsupported invocation %q", invocation)
	}
	if subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) != 1 {
		return fmt.Errorf("fingerprint mismatch")
	}
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(keyType + " " + keyData))
	if err != nil {
		return fmt.Errorf("invalid public key")
	}
	if parsed.Type() != keyType || subtle.ConstantTimeCompare([]byte(ssh.FingerprintSHA256(parsed)), []byte(expected)) != 1 {
		return fmt.Errorf("key does not match fingerprint")
	}
	_, err = fmt.Fprintf(w, "* %s %s\n", keyType, keyData)
	return err
}

func homeSSHKeyDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("home directory is not absolute")
	}
	return filepath.Join(home, ".ssh"), nil
}

// keyGrantPollInterval and keyGrantWaitTimeout bound how long ProxyCommand
// setup waits for the agent to install the freshly issued key grant.
const keyGrantPollInterval = 2 * time.Second
const keyGrantWaitTimeout = 2 * time.Minute

func getProxyHost(client *http.Client, apiURL string, session *Session, hostID string) (*Host, error) {
	req, err := http.NewRequest("GET", apiURL+"/hosts/"+url.PathEscape(hostID), nil)
	if err != nil {
		return nil, err
	}
	if session != nil {
		addSession(req, session)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("API returned HTTP %d", resp.StatusCode)
	}
	var host Host
	if err := json.NewDecoder(resp.Body).Decode(&host); err != nil {
		return nil, err
	}
	return &host, nil
}

func waitForKeyGrant(client *http.Client, apiURL string, session *Session, grantID string) error {
	deadline := time.Now().Add(keyGrantWaitTimeout)
	for attempt := 0; ; attempt++ {
		if attempt == 1 {
			fmt.Fprintln(os.Stderr, "Waiting for host agent to install SSH key...")
		}
		req, err := http.NewRequest("GET", apiURL+"/access/grants/"+url.PathEscape(grantID)+"/key-status?wait=1", nil)
		if err != nil {
			return err
		}
		if session != nil {
			addSession(req, session)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		var status struct {
			Installed bool `json:"installed"`
		}
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&status)
		resp.Body.Close()
		if decodeErr != nil {
			return decodeErr
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && status.Installed {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("SSH key grant was not installed in time")
		}
		time.Sleep(keyGrantPollInterval)
	}
}

func validateProxyInvocation(hostRef, endpointPort string, routeArgs []string) error {
	if hostRef == "" || strings.HasPrefix(hostRef, "-") || strings.ContainsAny(hostRef, " \t\r\n") {
		return fmt.Errorf("invalid host reference")
	}
	parts := strings.Split(endpointPort, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return fmt.Errorf("invalid endpoint")
	}
	if len(routeArgs) == 0 || len(routeArgs)%2 != 0 {
		return fmt.Errorf("explicit relay or direct route required")
	}
	for i := 0; i < len(routeArgs); i += 2 {
		switch routeArgs[i] {
		case "--direct-address", "--relay-url":
		default:
			return fmt.Errorf("unsupported route flag")
		}
		if routeArgs[i+1] == "" || strings.HasPrefix(routeArgs[i+1], "-") || strings.ContainsAny(routeArgs[i+1], " \t\r\n") {
			return fmt.Errorf("invalid route value")
		}
	}
	return nil
}

// pigeonsFileName resolves the platform-appropriate transport binary name;
// the Windows bundle ships pigeons.exe.
func pigeonsFileName(goos string) string {
	if goos == "windows" {
		return "pigeons.exe"
	}
	return "pigeons"
}

func findPigeons() string {
	name := pigeonsFileName(runtime.GOOS)
	if bin := os.Getenv("TERNAL_TRANSPORT_BIN"); bin != "" {
		if _, err := os.Stat(bin); err == nil {
			return bin
		}
	}

	execPath, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(execPath)
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}

	path, err := exec.LookPath(name)
	if err == nil {
		return path
	}

	return ""
}

func listHosts(client *http.Client, apiURL string, session *Session) ([]Host, error) {
	req, _ := http.NewRequest("GET", apiURL+"/hosts", nil)
	addSession(req, session)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("API returned HTTP %d", resp.StatusCode)
	}

	var hosts []Host
	if err := json.NewDecoder(resp.Body).Decode(&hosts); err != nil {
		return nil, err
	}
	return hosts, nil
}

func postJSON(client *http.Client, url string, body interface{}) (map[string]interface{}, error) {
	result, status, err := postJSONResponse(client, url, body)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		if message, _ := result["error"].(string); message != "" {
			return nil, fmt.Errorf("API returned HTTP %d: %s", status, message)
		}
		return nil, fmt.Errorf("API returned HTTP %d", status)
	}
	return result, nil
}

func postJSONResponse(client *http.Client, url string, body interface{}) (map[string]interface{}, int, error) {
	var reqBody io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		reqBody = bytes.NewReader(data)
	}

	req, err := http.NewRequest("POST", url, reqBody)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")

	session, err := loadSession()
	if err == nil {
		addSession(req, session)
		if session.CSRFToken != "" {
			req.Header.Set("X-CSRF-Token", session.CSRFToken)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	var result map[string]interface{}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil {
		return nil, resp.StatusCode, err
	}
	return result, resp.StatusCode, nil
}

func addSession(req *http.Request, session *Session) {
	if session.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+session.BearerToken)
		return
	}
	req.AddCookie(&http.Cookie{Name: "ternal_session", Value: session.Cookie})
}

func sessionPath() (string, error) {
	return sessionPathFor(currentAPIOrigin())
}

// currentAPIOrigin is the canonical origin this invocation talks to.
func currentAPIOrigin() string {
	return canonicalAPIOrigin(getEnv("TERNAL_API_URL", defaultAPIURL))
}

// canonicalAPIOrigin normalizes scheme/host case and a trailing slash so
// the same server always maps to the same session file.
func canonicalAPIOrigin(raw string) string {
	parsed, err := url.Parse(strings.TrimSuffix(raw, "/"))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return raw
	}
	return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host) + parsed.Path
}

// sessionPathFor namespaces the session file per API origin so a
// credential saved for one server is never sent to another.
func sessionPathFor(origin string) (string, error) {
	configDir := os.Getenv("TERNAL_CONFIG_DIR")
	if configDir == "" {
		var err error
		configDir, err = os.UserConfigDir()
		if err != nil {
			return "", err
		}
	}
	sum := sha256.Sum256([]byte(origin))
	return filepath.Join(configDir, "ternal", fmt.Sprintf("session-%x.json", sum[:8])), nil
}

func loadSession() (*Session, error) {
	if token := strings.TrimSpace(os.Getenv("TERNAL_AUTH_TOKEN")); token != "" {
		return &Session{BearerToken: token, ExpiresAt: time.Now().Add(time.Minute).Unix()}, nil
	}
	if cookie := os.Getenv("TERNAL_SESSION_COOKIE"); cookie != "" {
		return &Session{Cookie: cookie, CSRFToken: os.Getenv("TERNAL_CSRF_TOKEN"), ExpiresAt: time.Now().Add(time.Minute).Unix()}, nil
	}
	path, err := sessionPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var session Session
	if err := json.Unmarshal(data, &session); err != nil {
		return nil, err
	}
	// Refuse silent cross-origin reuse: the file is namespaced by origin
	// and the recorded origin must match this invocation's server.
	if session.APIURL == "" || session.APIURL != currentAPIOrigin() {
		return nil, fmt.Errorf("session is not valid for this API origin")
	}
	if session.ExpiresAt < time.Now().Unix() {
		return nil, fmt.Errorf("session expired")
	}
	return &session, nil
}

func loadSessionForLogout() (*Session, bool, error) {
	if cookie := os.Getenv("TERNAL_SESSION_COOKIE"); cookie != "" {
		return &Session{Cookie: cookie, CSRFToken: os.Getenv("TERNAL_CSRF_TOKEN")}, false, nil
	}
	path, err := sessionPath()
	if err != nil {
		return nil, false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	var session Session
	if err := json.Unmarshal(data, &session); err != nil {
		return nil, false, err
	}
	if session.APIURL == "" || session.APIURL != currentAPIOrigin() {
		return nil, false, fmt.Errorf("session is not valid for this API origin")
	}
	return &session, true, nil
}

func saveSession(session *Session) error {
	session.APIURL = currentAPIOrigin()
	path, err := sessionPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(session)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func removeSession() error {
	path, err := sessionPath()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func validateAPIURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("invalid TERNAL_API_URL")
	}
	loopback := isLoopbackHost(parsed.Hostname())
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && loopback) {
		return fmt.Errorf("TERNAL_API_URL must use HTTPS outside loopback development")
	}
	return nil
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// rewriteCTLPath replaces the bare recursive `ternalctl` command word with
// the absolute path of this executable, so SSH never resolves it via PATH.
// Only the `=ternalctl ` command position is rewritten; option values and
// opaque arguments are untouched.
func rewriteCTLPath(text, executable string) string {
	return strings.ReplaceAll(text, "=ternalctl ", "="+shellQuote(executable)+" ")
}

func shellQuote(value string) string {
	if !strings.ContainsAny(value, " \t'\\\"") {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
