package bootroot

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Run only in a disposable PID+mount+network namespace. The ordinary suite skips it.
func TestNativeRootSwitchInIsolatedNamespace(t *testing.T) {
	if os.Getenv("UFI_ROOTSWITCH_TEST") != "1" {
		t.Skip("explicit namespace integration")
	}
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		t.Fatal("refusing outside isolated PID1")
	}
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("/tmp", "ufi-native-root-")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".debian", "bin", "proc", "sys", "dev", "run", "boot"} {
		if err = os.MkdirAll(filepath.Join(root, p), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// Copy the static Go test binary; the new root contains no host interpreter.
	self, _ := os.Executable()
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "bin/marker"), b, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "expected-root"), []byte("native"), 0644); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(root, ".debian/do-not-overwrite")
	if err = os.WriteFile(blocked, []byte("retain"), 0600); err != nil {
		t.Fatal(err)
	}
	if SwitchRoot(root) == nil {
		t.Fatal("occupied fallback mountpoint accepted")
	}
	if _, err = os.Stat("/etc/os-release"); err != nil {
		t.Fatal("failed validation changed old root")
	}
	if err = os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err = SwitchRoot(root); err != nil {
		t.Fatal(err)
	}
	if err = syscall.Exec("/bin/marker", []string{"marker", "-test.run=^TestRootMarker$", "-test.v"}, append(os.Environ(), "UFI_ROOT_MARKER=1")); err != nil {
		t.Fatal(err)
	}
}

func TestBootMoveFailureRestoresFallbackInIsolatedNamespace(t *testing.T) {
	if os.Getenv("UFI_ROOTSWITCH_TEST") != "1" {
		t.Skip("explicit namespace integration")
	}
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		t.Fatal("refusing outside isolated PID1")
	}
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	// This hides the host's entire /boot before writing any test configuration.
	if err := syscall.Mount("tmpfs", "/boot", "tmpfs", 0, "mode=755"); err != nil {
		t.Fatal(err)
	}
	l := fixture(t)
	l.BootFile = "/boot/extlinux/extlinux.conf"
	write(t, l.BootFile, []byte(original))
	if _, err := PrepareTrial(l); err != nil {
		t.Fatal(err)
	}
	if err := ActivateTrial(l); err != nil {
		t.Fatal(err)
	}
	if err := MarkBooting(l); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UFI_CONFIRMED_FAILURE_TEST") == "1" {
		if err := ConfirmTrial(l); err != nil {
			t.Fatal(err)
		}
	}
	err := switchRoot(l.Target, func(from, to string) error {
		if to == "/boot" {
			return syscall.EPERM
		}
		return syscall.Mount(from, to, "", syscall.MS_MOVE, "")
	})
	var transition *TransitionError
	if !errors.As(err, &transition) || transition.BootFile != "/.debian/boot/extlinux/extlinux.conf" {
		t.Fatal("lost the verified boot mount location", err)
	}
	l.BootFile = transition.BootFile
	l.StateDir = "/.debian" + l.StateDir
	restarted := false
	restart := func() error {
		b, _ := os.ReadFile(l.BootFile)
		if string(b) != original {
			t.Fatal("restart before restore")
		}
		restarted = true
		return nil
	}
	if err = RestoreBootFailureAndRestart(l, restart); err != nil || !restarted {
		t.Fatal("fake recovery restart failed")
	}
	b, _ := os.ReadFile(l.BootFile)
	if !strings.HasPrefix(string(b), "linux /vmlinuz\n") {
		t.Fatal("fallback missing")
	}
}

func TestRootMarker(t *testing.T) {
	if os.Getenv("UFI_ROOT_MARKER") != "1" {
		t.Skip("marker only")
	}
	if os.Getpid() != 1 {
		t.Fatal("not PID1")
	}
	b, err := os.ReadFile("/expected-root")
	if err != nil || string(b) != "native" {
		t.Fatal("root did not switch")
	}
	if _, err = os.Stat("/.debian/etc/os-release"); err != nil {
		t.Fatal("fallback root not retained")
	}
	// Ensure executable lookup is inside the switched root.
	if _, err = exec.LookPath("a-command-that-does-not-exist"); err == nil {
		t.Fatal("unexpected command")
	}
}
