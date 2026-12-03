//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSSHDescendantSignalCleanup(t *testing.T) {
	switch os.Getenv("TERNAL_SSH_LIFECYCLE_HELPER") {
	case "main":
		os.Args = []string{"ternalctl", "ssh", "edge"}
		main()
		os.Exit(0)
	case "bridge":
		conn, err := net.Dial("unix", os.Getenv("TERNAL_SSH_CONTROL"))
		if err != nil {
			os.Exit(2)
		}
		ignoredHUP, ignoredINT, ignoredTERM := signal.Ignored(syscall.SIGHUP), signal.Ignored(syscall.SIGINT), signal.Ignored(syscall.SIGTERM)
		signals := make(chan os.Signal, 1)
		// Notify changes dispositions; observed signals are not evidence of default behavior.
		signal.Notify(signals, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(signals)
		_, _ = fmt.Fprintf(conn, "%d %d %t %t %t\n", os.Getpid(), os.Getppid(), ignoredHUP, ignoredINT, ignoredTERM)
		input := make(chan error, 1)
		go func() { _, err := io.Copy(io.Discard, os.Stdin); input <- err }()
		control := make(chan struct{}, 1)
		go func() { _, _ = bufio.NewReader(conn).ReadString('\n'); control <- struct{}{} }()
		reason := "cleanup"
		select {
		case err := <-input:
			if err == nil {
				reason = "stdin-eof"
			} else {
				reason = "stdin-error"
			}
		case sig := <-signals:
			reason = "signal:" + sig.String()
		case <-control:
		}
		_, _ = fmt.Fprintf(conn, "%s\n", reason)
		_ = conn.Close()
		os.Exit(0)
	}
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH client is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, ssh, "-V")
	probe.WaitDelay = time.Second
	version, err := probe.CombinedOutput()
	if err != nil || !strings.Contains(string(version), "OpenSSH_") {
		t.Skipf("installed ssh is not a verified OpenSSH client: path=%s version=%q error=%v", ssh, version, err)
	}
	t.Logf("OpenSSH path=%s version=%s", ssh, strings.TrimSpace(string(version)))
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "ternal-ssh-lifecycle-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			listener, err := net.Listen("unix", filepath.Join(dir, "control"))
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := os.Chmod(filepath.Join(dir, "control"), 0600); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			quoted := "'" + strings.ReplaceAll(exe, "'", "'\\''") + "'"
			proxy := "ProxyCommand=env TERNAL_SSH_LIFECYCLE_HELPER=bridge " + quoted + " -test.run=^TestSSHDescendantSignalCleanup$"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/hosts":
					_, _ = w.Write([]byte(`[{"id":"host-test","name":"edge","ssh_user":"test"}]`))
				case "/access/ssh":
					args := []string{
						"-F", "/dev/null", "-o", proxy,
						"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
						"-o", "IdentityFile=none", "-o", "IdentityAgent=none",
						"-o", "UserKnownHostsFile=/dev/null", "-o", "GlobalKnownHostsFile=/dev/null",
						"-o", "StrictHostKeyChecking=yes", "test@127.0.0.1",
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"program": ssh, "args": args, "grant_id": "grant-test"})
				case "/access/grants/grant-test/key-status":
					_, _ = w.Write([]byte(`{"installed":true}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			cmd := exec.Command(exe, "-test.run=^TestSSHDescendantSignalCleanup$")
			cmd.Env = append(os.Environ(), "TERNAL_SSH_LIFECYCLE_HELPER=main", "TERNAL_SSH_CONTROL="+filepath.Join(dir, "control"), "TERNAL_API_URL="+server.URL, "TERNAL_DEV_HEADERS=1", "TERNAL_SESSION_COOKIE=test", "TERNAL_CONFIG_DIR="+dir, "HOME="+dir)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			var waitErr error
			go func() { waitErr = cmd.Wait(); close(done) }()
			var conn net.Conn
			var reader *bufio.Reader
			identities := map[int]string{}
			defer func() {
				if conn != nil {
					_, _ = conn.Write([]byte("stop\n"))
					_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
					if reader != nil {
						_, _ = reader.ReadString('\n')
					}
					_ = conn.Close()
				}
				select {
				case <-done:
				default:
					_ = cmd.Process.Kill()
				}
				select {
				case <-done:
					if t.Failed() {
						t.Logf("wrapper stderr: %s", stderr.String())
					}
				case <-time.After(3 * time.Second):
					t.Error("wrapper cleanup timed out")
				}
				for pid, identity := range identities {
					gone := false
					for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
						out, err := exec.Command("ps", "-o", "lstart=", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
						if err == nil && strings.TrimSpace(string(out)) != identity {
							gone = true
							break
						}
						if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
							gone = true
							break
						}
						time.Sleep(20 * time.Millisecond)
					}
					if !gone {
						t.Errorf("descendant PID %d remains or could not be verified after cleanup (identity %q)", pid, identity)
					}
				}
			}()
			_ = listener.(*net.UnixListener).SetDeadline(time.Now().Add(10 * time.Second))
			conn, err = listener.Accept()
			if err != nil {
				t.Fatalf("bridge did not start: %v", err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			reader = bufio.NewReader(conn)
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			var bridge, parent int
			var ignoredHUP, ignoredINT, ignoredTERM bool
			if _, err := fmt.Sscanf(line, "%d %d %t %t %t", &bridge, &parent, &ignoredHUP, &ignoredINT, &ignoredTERM); err != nil {
				t.Fatal(err)
			}
			t.Logf("bridge initial ignored signals: HUP=%t INT=%t TERM=%t", ignoredHUP, ignoredINT, ignoredTERM)
			// Establish the process chain before sending a signal; never signal a recorded PID.
			chain := []int{bridge, parent}
			for p := parent; p != cmd.Process.Pid && p > 1 && len(chain) < 8; {
				out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(p)).Output()
				if err != nil {
					t.Fatalf("inspect parent %d: %v", p, err)
				}
				p, err = strconv.Atoi(strings.TrimSpace(string(out)))
				if err != nil {
					t.Fatal(err)
				}
				chain = append(chain, p)
			}
			if chain[len(chain)-1] != cmd.Process.Pid {
				t.Fatalf("bridge is not a descendant of wrapper: %v", chain)
			}
			for _, pid := range chain[:len(chain)-1] {
				out, err := exec.Command("ps", "-o", "lstart=", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
				if err != nil {
					t.Fatalf("inspect descendant identity %d: %v", pid, err)
				}
				identities[pid] = strings.TrimSpace(string(out))
			}
			sshPID := 0
			for _, pid := range chain[1 : len(chain)-1] {
				out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
				if err == nil && filepath.Base(strings.TrimSpace(string(out))) == filepath.Base(ssh) {
					sshPID = pid
				}
			}
			if sshPID == 0 {
				t.Fatalf("OpenSSH not found in process chain: %v", chain)
			}
			t.Logf("wrapper=%d bridge ancestry=%v", cmd.Process.Pid, chain)
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			reason, err := reader.ReadString('\n')
			if err != nil {
				t.Errorf("bridge exit reason unavailable before cleanup: %v", err)
			}
			reason = strings.TrimSpace(reason)
			if reason != "stdin-eof" && !strings.HasPrefix(reason, "signal:") {
				t.Errorf("bridge did not exit causally before cleanup: %q", reason)
			}
			t.Logf("bridge observed exit reason: %s", reason)
			sshAlive := true
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
				out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(sshPID)).Output()
				if err != nil || filepath.Base(strings.TrimSpace(string(out))) != filepath.Base(ssh) {
					sshAlive = false
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if sshAlive {
				t.Errorf("OpenSSH PID %d still present before cooperative cleanup", sshPID)
			}
			select {
			case <-done:
				var exitErr *exec.ExitError
				if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 128+int(sig) {
					t.Errorf("wrapper exit after %s: %v", sig, waitErr)
				}
			case <-time.After(8 * time.Second):
				t.Error("wrapper wait did not complete after signal")
			}
		})
	}
}
