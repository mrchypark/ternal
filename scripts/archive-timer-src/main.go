//go:build darwin || linux

// Command archive-timer bounds a single Unix archive probe on hosts without
// GNU timeout. It accepts no timeout options: the release budget is fixed.
package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(125)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := run(ctx, 20*time.Second, 2*time.Second, os.Args[1:]...)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, limit, grace time.Duration, args ...string) int {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return 127
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0
		}
		if e, ok := err.(*exec.ExitError); ok && e.ExitCode() > 0 {
			return e.ExitCode()
		}
		return 125
	case <-time.After(limit):
	case <-ctx.Done():
	}
	// Only the isolated probe process group receives these signals.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	finished := false
	select {
	case <-done:
		finished = true
	case <-time.After(grace):
	}
	// A direct child can exit on TERM while a descendant remains. Always
	// terminate the whole probe group before returning.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if !finished {
		<-done
	}
	return 124
}
