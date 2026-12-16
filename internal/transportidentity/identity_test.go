package transportidentity

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

const testPrivate = "feinwktkfeinwktkfeinwktkfeinwktkfeinwktkfeinwktkfeiy"
const testPublic = "df9sse9bp1nuftim3yhxiuk6w6r5hddsskjygpydux7esxjstioo"
const testID = "197f6b23e16c8532c6abc838facd5ea789be0c76b2920334039bfa8b3d368d61"

func TestExistingIdentityAndPublicRecovery(t *testing.T) {
	requireUnix(t)
	dir := t.TempDir()
	private := filepath.Join(dir, "pigeons_ed25519")
	public := private + ".pub"
	if err := os.WriteFile(private, []byte(testPrivate), 0600); err != nil {
		t.Fatal(err)
	}
	for _, existing := range []string{"", "bad", testPublic} {
		if existing != "" {
			if err := os.WriteFile(public, []byte(existing), 0600); err != nil {
				t.Fatal(err)
			}
		}
		seed, id, err := Load(dir)
		if err != nil || id != testID || !bytes.Equal(seed, bytes.Repeat([]byte{42}, 32)) {
			t.Fatalf("Load: id=%s err=%v", id, err)
		}
		got, err := os.ReadFile(public)
		if err != nil || string(got) != testPublic {
			t.Fatalf("public=%q err=%v", got, err)
		}
		got, err = os.ReadFile(private)
		if err != nil || string(got) != testPrivate {
			t.Fatalf("private changed: %v", err)
		}
	}
}

func TestInvalidAndOrphanKeysFailClosed(t *testing.T) {
	requireUnix(t)
	for _, name := range []string{"pigeons_ed25519", "pigeons_ed25519.pub"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("bad"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Load(dir); err == nil {
				t.Fatal("expected error")
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != "bad" {
				t.Fatalf("file changed: %v", err)
			}
		})
	}
}

func TestConcurrentCreation(t *testing.T) {
	requireUnix(t)
	dir := filepath.Join(t.TempDir(), "keys")
	const n = 32
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); _, ids[i], errs[i] = Load(dir) }()
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil || ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("identity %d: %q %v", i, ids[i], errs[i])
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, "pigeons_ed25519"))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("private permissions: %v %v", info, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("temporary files remain: %v %v", entries, err)
	}
}

func TestConcurrentProcessCreation(t *testing.T) {
	requireUnix(t)
	if dir := os.Getenv("TERNAL_IDENTITY_TEST_DIR"); dir != "" {
		_, id, err := Load(dir)
		if err != nil {
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString(id)
		os.Exit(0)
	}
	dir := filepath.Join(t.TempDir(), "keys")
	const n = 8
	cmds := make([]*exec.Cmd, n)
	outputs := make([]bytes.Buffer, n)
	for i := range n {
		cmds[i] = exec.Command(os.Args[0], "-test.run=^TestConcurrentProcessCreation$")
		cmds[i].Env = append(os.Environ(), "TERNAL_IDENTITY_TEST_DIR="+dir)
		cmds[i].Stdout = &outputs[i]
		if err := cmds[i].Start(); err != nil {
			for j := range i {
				_ = cmds[j].Wait()
			}
			t.Fatal(err)
		}
	}
	for i := range n {
		if err := cmds[i].Wait(); err != nil {
			t.Errorf("process %d: %v", i, err)
		}
	}
	for i := range n {
		if outputs[i].Len() != 64 || outputs[i].String() != outputs[0].String() {
			t.Errorf("process %d produced a different identity", i)
		}
	}
}

func TestReadOnlyExistingIdentity(t *testing.T) {
	requireUnix(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pigeons_ed25519"), []byte(testPrivate), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pigeons_ed25519.pub"), []byte(testPublic), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	_, id, err := Load(dir)
	if err != nil || id != testID {
		t.Fatalf("read-only Load: id=%s err=%v", id, err)
	}
}

func TestPrivateKeyPermissions(t *testing.T) {
	requireUnix(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "pigeons_ed25519")
	if err := os.WriteFile(path, []byte(testPrivate), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0644, 0620, 0604} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(dir); err == nil {
			t.Errorf("accepted private key with mode %04o", mode)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != testPrivate {
			t.Fatalf("private key changed: %v", err)
		}
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, id, err := Load(dir); err != nil || id != testID {
		t.Fatalf("secure key rejected: %s %v", id, err)
	}
}

func TestWindowsFailsClosed(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only guard")
	}
	if _, _, err := Load(t.TempDir()); err == nil {
		t.Fatal("unverified Windows ACL accepted")
	}
}

func requireUnix(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification not implemented")
	}
}
