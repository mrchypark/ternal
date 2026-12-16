//go:build unix

package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTransportProxyTermination(t *testing.T) {
	if mode := os.Getenv("TERNAL_LIFECYCLE_HELPER"); mode != "" {
		os.Args = []string{"ternalctl", "transport-proxy", strings.Repeat("a", 64), "--relay-url", "https://relay.example"}
		if mode == "proxy" {
			os.Args = []string{"ternalctl", "proxy", "host-1", strings.Repeat("a", 64) + ":22", "--relay-url", "https://relay.example"}
		}
		main()
		os.Exit(0)
	}
	for _, mode := range []string{"transport-proxy", "proxy", "ignore-term"} {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
			if mode == "ignore-term" && sig != syscall.SIGTERM {
				continue
			}
			t.Run(mode+"/"+sig.String(), func(t *testing.T) {
				dir := t.TempDir()
				pidFile := filepath.Join(dir, "pid")
				bin := filepath.Join(dir, "transport")
				script := "#!/bin/sh\necho $$ > \"$TERNAL_CHILD_PID\"\nexec cat >/dev/null\n"
				if mode == "ignore-term" {
					script = "#!/bin/sh\ntrap '' TERM\necho $$ > \"$TERNAL_CHILD_PID\"\nexec cat >/dev/null\n"
				}
				if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command(os.Args[0], "-test.run=^TestTransportProxyTermination$")
				cmd.Env = append(os.Environ(), "TERNAL_LIFECYCLE_HELPER="+mode, "HOME="+dir, "TERNAL_CONFIG_DIR="+dir, "TERNAL_TRANSPORT_BIN="+bin, "TERNAL_CHILD_PID="+pidFile)
				if mode == "proxy" {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						switch r.URL.Path {
						case "/hosts/host-1":
							_, _ = w.Write([]byte(`{"id":"host-1","ssh_user":"ops"}`))
						case "/access/ssh":
							_, _ = w.Write([]byte(`{"grant_id":"grant-1"}`))
						case "/access/grants/grant-1/key-status":
							_, _ = w.Write([]byte(`{"installed":true}`))
						case "/access/relay-grants":
							_, _ = w.Write([]byte(`{}`))
						default:
							http.NotFound(w, r)
						}
					}))
					defer server.Close()
					cmd.Env = append(cmd.Env, "TERNAL_API_URL="+server.URL, "TERNAL_DEV_HEADERS=1", "TERNAL_SESSION_COOKIE=", "TERNAL_CSRF_TOKEN=")
				}
				stdin, err := cmd.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					_ = stdin.Close()
					t.Fatal(err)
				}
				done := make(chan struct{})
				var waitErr error
				var pid int
				go func() { waitErr = cmd.Wait(); close(done) }()
				defer func() {
					_ = stdin.Close()
					_ = cmd.Process.Kill()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Error("proxy cleanup timed out")
					}
					if pid != 0 {
						deadline := time.Now().Add(3 * time.Second)
						for time.Now().Before(deadline) {
							if syscall.Kill(pid, 0) == syscall.ESRCH {
								return
							}
							time.Sleep(20 * time.Millisecond)
						}
						t.Errorf("transport child PID %d still present after cleanup", pid)
					}
				}()
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					if b, err := os.ReadFile(pidFile); err == nil {
						pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
						if pid > 0 {
							break
						}
					}
					time.Sleep(20 * time.Millisecond)
				}
				if pid == 0 {
					t.Fatal("transport did not start")
				}
				started := time.Now()
				if err := cmd.Process.Signal(sig); err != nil {
					t.Fatal(err)
				}
				select {
				case <-done:
				case <-time.After(9 * time.Second):
					t.Fatal("proxy did not exit")
				}
				if mode == "ignore-term" && time.Since(started) < 5*time.Second {
					t.Fatal("TERM-ignoring child exited before the fallback deadline")
				}
				var exitErr *exec.ExitError
				if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 128+int(sig) {
					t.Fatalf("proxy exit for %s: %v", sig, waitErr)
				}
				deadline = time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
						pid = 0
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
				t.Fatalf("transport child %d survived proxy %s", pid, sig)
			})
		}
	}
}

func TestTransportProxyPreservesStreams(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "transport")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nread -r line\nprintf 'reply:%s\\n' \"$line\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTransportProxyTermination$")
	cmd.Env = append(os.Environ(), "TERNAL_LIFECYCLE_HELPER=1", "HOME="+dir, "TERNAL_TRANSPORT_BIN="+bin)
	cmd.Stdin = strings.NewReader("hello\n")
	out, err := cmd.Output()
	if err != nil || string(out) != "reply:hello\n" {
		t.Fatalf("output=%q err=%v", out, err)
	}
}

func TestTransportProxyPreservesExitStatus(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "transport")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 37\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTransportProxyTermination$")
	cmd.Env = append(os.Environ(), "TERNAL_LIFECYCLE_HELPER=1", "HOME="+dir, "TERNAL_TRANSPORT_BIN="+bin)
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 37 {
		t.Fatalf("exit status: %v", err)
	}
}
