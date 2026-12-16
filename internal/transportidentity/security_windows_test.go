package transportidentity

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsLoadRecoveryAndInvalidKeys(t *testing.T) {
	t.Skip("Windows key lifecycle remains fail-closed until concurrent recovery is verified")
	dir := t.TempDir()
	private := filepath.Join(dir, "pigeons_ed25519")
	public := private + ".pub"
	if err := writeKey(private, bytes.Repeat([]byte{42}, 32), false); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", "bad", testPublic} {
		if value != "" {
			if err := os.WriteFile(public, []byte(value), 0600); err != nil {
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
	}
	if err := os.Remove(private); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(dir); err == nil {
		t.Fatal("accepted orphan public key")
	}
	if err := os.Remove(public); err != nil {
		t.Fatal(err)
	}
	f, err := createKeyTemp(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("bad"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.Name(), private); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(dir); err == nil {
		t.Fatal("accepted invalid private key")
	}
	got, err := os.ReadFile(private)
	if err != nil || string(got) != "bad" {
		t.Fatalf("invalid private key changed: %v", err)
	}
}

func TestWindowsPrivateTempACL(t *testing.T) {
	f, err := createKeyTemp(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(sid) {
		t.Fatalf("created key owner differs from token user: %v", err)
	}
	if err := checkPrivateFile(f); err != nil {
		t.Fatalf("created key ACL: %v", err)
	}
}

func TestWindowsRejectsPermissiveACL(t *testing.T) {
	f, err := createKeyTemp(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	f, err = os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := checkPrivateFile(f); err == nil {
		t.Fatal("accepted a key accessible to Everyone")
	}
}
