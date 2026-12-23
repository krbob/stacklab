//go:build linux || darwin

package gitworkspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRestoreFilePreservesExtendedAttributesAndRestoresExecuteBit(t *testing.T) {
	t.Parallel()
	s, root := deletionService(t)
	const path = "config/samba/app.conf"
	target := filepath.Join(root, path)
	mustWriteFile(t, target, "changed\n")
	if err := os.Chmod(target, 0o700); err != nil {
		t.Fatal(err)
	}
	const key, value = "user.stacklab.restore", "keep me"
	if err := unix.Setxattr(target, key, []byte(value), 0); err != nil {
		if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
			t.Skipf("extended attributes unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := s.RestoreFile(t.Context(), restoreRequest(t, s, path)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(value))
	if n, err := unix.Getxattr(target, key, buf); err != nil || n != len(value) || string(buf) != value {
		t.Fatalf("restored attribute = %q, %v", buf, err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("restored file = %v, %v, want mode 0600", info, err)
	}
}
