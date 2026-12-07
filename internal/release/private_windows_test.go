package release

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRejectSharedWindowsStage(t *testing.T) {
	for _, name := range []string{"versions directory", "executable"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			p, err := f.stage()
			if err != nil {
				t.Fatal(err)
			}
			if name == "versions directory" {
				p = f.root
			}
			// Add Everyone read access while retaining full access for the owner.
			user, err := windows.GetCurrentProcessToken().GetTokenUser()
			if err != nil {
				t.Fatal(err)
			}
			sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FR;;;WD)")
			if err != nil {
				t.Fatal(err)
			}
			acl, _, err := sd.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := VerifyLocal(f.keyFile, f.root, testVersion); err == nil {
				t.Fatal("accepted shared staging permissions for rollback")
			}
			if _, err := f.stage(); err == nil {
				t.Fatal("accepted shared staging permissions for reuse")
			}
		})
	}
}

func TestRejectLinkedWindowsStage(t *testing.T) {
	f := newFixture(t)
	target := t.TempDir()
	if err := os.Symlink(target, f.root); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	f.root = filepath.Join(f.root, "versions")
	if _, err := f.stage(); err == nil {
		t.Fatal("staged through linked parent")
	}
	if _, err := os.Stat(filepath.Join(target, "versions")); !os.IsNotExist(err) {
		t.Fatalf("created destination through link: %v", err)
	}
}
