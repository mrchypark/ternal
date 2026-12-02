package transportidentity

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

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
