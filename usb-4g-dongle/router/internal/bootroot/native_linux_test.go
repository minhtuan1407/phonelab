package bootroot

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestBootDeviceRequiresOriginalGPTUUIDAndExt2Identity(t *testing.T) {
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk")
	part := filepath.Join(dir, "partition")
	image := make([]byte, 512*34)
	header := image[512:1024]
	copy(header, "EFI PART")
	binary.LittleEndian.PutUint32(header[8:], 0x10000)
	binary.LittleEndian.PutUint32(header[12:], 92)
	binary.LittleEndian.PutUint64(header[24:], 1)
	binary.LittleEndian.PutUint64(header[72:], 2)
	binary.LittleEndian.PutUint32(header[80:], 128)
	binary.LittleEndian.PutUint32(header[84:], 128)
	entry := image[1024+13*128:]
	copy(entry[16:], []byte{0x11, 0x11, 0x11, 0x11, 0x22, 0x22, 0x33, 0x43, 0x84, 0x44, 0x55, 0x55, 0x55, 0x55, 0x55, 0x52})
	binary.LittleEndian.PutUint64(entry[32:], 347174)
	binary.LittleEndian.PutUint64(entry[40:], 478245)
	binary.LittleEndian.PutUint32(header[88:], crc32.ChecksumIEEE(image[1024:]))
	binary.LittleEndian.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
	sb := make([]byte, 2048)
	sb[1080] = 0x53
	sb[1081] = 0xef
	copy(sb[1128:], []byte{0x11, 0x11, 0x11, 0x11, 0x22, 0x22, 0x43, 0x33, 0x84, 0x44, 0x55, 0x55, 0x55, 0x55, 0x55, 0x53})
	write(t, disk, image)
	write(t, part, sb)
	if err := CheckBootDevice(disk, part); err != nil {
		t.Fatal(err)
	}
	sb[1128] ^= 1
	write(t, part, sb)
	if CheckBootDevice(disk, part) == nil {
		t.Fatal("wrong filesystem accepted")
	}
	sb[1128] ^= 1
	write(t, part, sb)
	image[1024+13*128+16] ^= 1
	os.WriteFile(disk, image, 0600)
	if CheckBootDevice(disk, part) == nil {
		t.Fatal("corrupt GPT accepted")
	}
}

func TestNativeCandidateInitExecInIsolatedNamespace(t *testing.T) {
	if os.Getenv("UFI_NATIVE_CANDIDATE_TEST") != "1" {
		t.Skip("explicit native namespace only")
	}
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		t.Fatal("refusing outside private root PID1")
	}
	if err := MountEarlyFilesystems(); err != nil {
		t.Fatal(err)
	}
	if !BoardMatches() {
		t.Fatal("board identity mismatch")
	}
	if err := MountBoot(); err != nil {
		t.Fatal(err)
	}
	l := DefaultLayout("/")
	if _, err := ValidateRoot(l); err != nil {
		t.Fatal(err)
	}
	if err := SwitchRoot(l.Target); err != nil {
		t.Fatal(err)
	}
	// Exercise the actual BusyBox init executable and musl loader as a shell,
	// without starting any OpenRC runlevel or competing hardware daemon.
	if err := syscall.Exec("/sbin/init", []string{"sh", "-c", `test "$$" = 1 && test "$(cat /etc/alpine-release)" = 3.24.4 && test -e /.debian/etc/debian_version && printf 'Namespace-only actual Alpine init executable and root switch passed\n'`}, os.Environ()); err != nil {
		t.Fatal(err)
	}
}

func TestEarlyMountsOnNativeBoardInIsolatedNamespace(t *testing.T) {
	if os.Getenv("UFI_EARLY_NATIVE_TEST") != "1" {
		t.Skip("explicit native namespace only")
	}
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		t.Fatal("refusing outside private root PID1")
	}
	if err := MountEarlyFilesystems(); err != nil {
		t.Fatal(err)
	}
	if !BoardMatches() {
		t.Fatal("board identity mismatch")
	}
	if err := MountBoot(); err != nil {
		t.Fatal("verified boot mount", err)
	}
	if _, err := ValidateRoot(DefaultLayout("/")); err != nil {
		t.Fatal("candidate root", err)
	}
	t.Log("Actual board early mounts, boot identity and candidate passed without reboot")
}
