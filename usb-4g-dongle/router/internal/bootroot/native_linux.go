package bootroot

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func readAt(path string, offset int64, size int) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b := make([]byte, size)
	_, e = f.ReadAt(b, offset)
	return b, e
}

// This unit's exact GPT and ext2 filesystem identity are validated before mount.
func CheckBootDevice(disk, partition string) error {
	h, e := readAt(disk, 512, 512)
	if e != nil {
		return e
	}
	if string(h[:8]) != "EFI PART" || binary.LittleEndian.Uint32(h[12:]) != 92 || binary.LittleEndian.Uint64(h[24:]) != 1 || binary.LittleEndian.Uint64(h[72:]) != 2 || binary.LittleEndian.Uint32(h[80:]) != 128 || binary.LittleEndian.Uint32(h[84:]) != 128 {
		return errors.New("unexpected GPT geometry")
	}
	crc := binary.LittleEndian.Uint32(h[16:])
	binary.LittleEndian.PutUint32(h[16:], 0)
	if crc32.ChecksumIEEE(h[:92]) != crc {
		return errors.New("GPT header checksum mismatch")
	}
	table, e := readAt(disk, 1024, 128*128)
	if e != nil {
		return e
	}
	if crc32.ChecksumIEEE(table) != binary.LittleEndian.Uint32(h[88:]) {
		return errors.New("GPT array checksum mismatch")
	}
	entry := table[13*128 : 14*128]
	if hex.EncodeToString(entry[16:32]) != "11111111222233438444555555555552" || binary.LittleEndian.Uint64(entry[32:]) != 347174 || binary.LittleEndian.Uint64(entry[40:]) != 478245 {
		return errors.New("boot PARTUUID or bounds mismatch")
	}
	sb, e := readAt(partition, 1024, 128)
	if e != nil {
		return e
	}
	if binary.LittleEndian.Uint16(sb[56:]) != 0xef53 || hex.EncodeToString(sb[104:120]) != "11111111222243338444555555555553" {
		return errors.New("boot filesystem identity mismatch")
	}
	return nil
}

func MountEarlyFilesystems() error {
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		return errors.New("early mounts require root PID1")
	}
	if e := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); e != nil {
		return e
	}
	for _, m := range []struct {
		source, target, fs, data string
		flags                    uintptr
	}{
		{"proc", "/proc", "proc", "", syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC},
		{"sysfs", "/sys", "sysfs", "", syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC},
		{"devtmpfs", "/dev", "devtmpfs", "mode=755", syscall.MS_NOSUID},
		{"tmpfs", "/run", "tmpfs", "mode=755,size=32m", syscall.MS_NOSUID | syscall.MS_NODEV},
	} {
		if e := os.MkdirAll(m.target, 0755); e != nil {
			return e
		}
		if m.fs == "devtmpfs" {
			fs, e := mountedFilesystem(m.target)
			if e != nil {
				return e
			}
			if fs == "devtmpfs" {
				continue
			}
			if fs != "" {
				return errors.New("unexpected mounted device filesystem")
			}
		}
		if e := syscall.Mount(m.source, m.target, m.fs, m.flags, m.data); e != nil {
			return fmt.Errorf("mount %s: %w", m.target, e)
		}
	}
	return nil
}

func MountBoot() error {
	if e := CheckBootDevice("/dev/mmcblk0", "/dev/mmcblk0p14"); e != nil {
		return e
	}
	if e := os.MkdirAll("/boot", 0755); e != nil {
		return e
	}
	fs, e := mountedFilesystem("/boot")
	if e != nil {
		return e
	}
	if fs != "" {
		root, er := os.Stat("/boot")
		if er != nil {
			return er
		}
		device, er := os.Stat("/dev/mmcblk0p14")
		if er != nil {
			return er
		}
		r := root.Sys().(*syscall.Stat_t)
		d := device.Sys().(*syscall.Stat_t)
		if (fs != "ext2" && fs != "ext4") || r.Dev != d.Rdev || r.Ino != 2 {
			return errors.New("unexpected existing boot mount")
		}
		return nil
	}
	return syscall.Mount("/dev/mmcblk0p14", "/boot", "ext2", syscall.MS_NOATIME|syscall.MS_NOSUID|syscall.MS_NODEV, "")
}

func BoardMatches() bool {
	b, e := os.ReadFile("/sys/firmware/devicetree/base/compatible")
	return e == nil && bytes.Contains(b, []byte("thwc,ufi001c\x00"))
}

// SwitchRoot retains the Debian filesystem at /.debian for recovery. Call only
// as native PID1, or inside the explicit disposable namespace integration test.
func SwitchRoot(target string) error {
	return switchRoot(target, func(from, to string) error { return syscall.Mount(from, to, "", syscall.MS_MOVE, "") })
}

type TransitionError struct {
	Cause    error
	BootFile string
}

func (e *TransitionError) Error() string { return e.Cause.Error() }
func (e *TransitionError) Unwrap() error { return e.Cause }

func switchRoot(target string, move func(string, string) error) error {
	if os.Geteuid() != 0 || os.Getpid() != 1 {
		return errors.New("root switch requires root PID1")
	}
	if e := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); e != nil {
		return e
	}
	if e := validateMountDestinations(target, 0, true); e != nil {
		return e
	}
	st, e := os.Lstat(target)
	if e != nil || !st.IsDir() {
		return errors.New("invalid new root")
	}
	old := filepath.Join(target, ".debian")
	if e = os.MkdirAll(old, 0700); e != nil {
		return e
	}
	entries, e := os.ReadDir(old)
	if e != nil || len(entries) != 0 {
		return errors.New("fallback mountpoint is not empty")
	}
	if e = syscall.Mount(target, target, "", syscall.MS_BIND, ""); e != nil {
		return e
	}
	if e = syscall.PivotRoot(target, old); e != nil {
		syscall.Unmount(target, 0)
		return e
	}
	bootFile := "/.debian/boot/extlinux/extlinux.conf"
	fail := func(e error) error { return &TransitionError{Cause: e, BootFile: bootFile} }
	if e = os.Chdir("/"); e != nil {
		return fail(e)
	}
	// Boot first: a subsequent failure can still restore the fallback boot file.
	for _, name := range []string{"boot", "proc", "sys", "dev", "run"} {
		from := "/.debian/" + name
		// Non-mounted directories are left in Debian. This is needed by host fixtures.
		mounted, e := isMount(from)
		if e != nil {
			return fail(e)
		}
		if !mounted {
			continue
		}
		if e = os.MkdirAll("/"+name, 0755); e != nil {
			return fail(e)
		}
		if e = move(from, "/"+name); e != nil {
			return fail(e)
		}
		if name == "boot" {
			bootFile = "/boot/extlinux/extlinux.conf"
		}
	}
	return nil
}

func isMount(path string) (bool, error) {
	fs, e := mountedFilesystem(path)
	return fs != "", e
}

func mountedFilesystem(path string) (string, error) {
	// proc may not yet have been moved after pivot.
	data, e := os.ReadFile("/proc/self/mountinfo")
	if e != nil {
		data, e = os.ReadFile("/.debian/proc/self/mountinfo")
	}
	if e != nil {
		return "", e
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) > 4 && f[4] == path {
			for i, v := range f {
				if v == "-" && i+1 < len(f) {
					return f[i+1], nil
				}
			}
			return "", errors.New("invalid mount observation")
		}
	}
	return "", nil
}

func VerifyActive(l Layout, confirmed bool) error {
	r, e := ReadRecord(l)
	if e != nil {
		return e
	}
	if r.Phase != "armed" && r.Phase != "booting" && !(confirmed && r.Phase == "confirmed") {
		return errors.New("trial not active")
	}
	b, e := bounded(l.BootFile, 8192)
	if e != nil || digest(b) != r.TrialSHA {
		return errors.New("active boot checksum mismatch")
	}
	if r.Phase == "confirmed" {
		return validateEstablishedRoot(l)
	}
	if _, e = verifiedFallback(l, r); e != nil {
		return e
	}
	if e = validateEarlyEntry(l); e != nil {
		return e
	}
	if e = validateMountDestinations(l.Target, l.Owner, true); e != nil {
		return e
	}
	m, e := ValidateRoot(l)
	if e != nil || m != r.ManifestSHA {
		return errors.New("active root checksum mismatch")
	}
	return nil
}

// Initial trials are fully hash-pinned. Once confirmed, normal apk upgrades
// may change programs; subsequent boots require an owned native Alpine init.
func validateEstablishedRoot(l Layout) error {
	st, e := os.Lstat(l.Target)
	if e != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != l.Owner {
		return errors.New("unsafe established root")
	}
	real, e := filepath.EvalSymlinks(l.Target)
	if e != nil || real != filepath.Clean(l.Target) {
		return errors.New("symlink established root")
	}
	path, e := Inside(l.Target, "etc/alpine-release")
	if e != nil {
		return e
	}
	release, e := bounded(path, 128)
	if e != nil || !strings.HasPrefix(strings.TrimSpace(string(release)), "3.24.") {
		return errors.New("unexpected Alpine branch")
	}
	for _, name := range []string{"bin/busybox", "sbin/init", "sbin/openrc", "lib/ld-musl-aarch64.so.1"} {
		path, e = Inside(l.Target, name)
		if e != nil {
			return e
		}
		if e = validateNativeExecutable(path, l.Owner); e != nil {
			return e
		}
	}
	return nil
}

func validateNativeExecutable(path string, owner uint32) error {
	st, e := os.Lstat(path)
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Mode().Perm()&0111 == 0 || st.Sys().(*syscall.Stat_t).Uid != owner {
		return errors.New("unsafe native executable")
	}
	b, e := readAt(path, 0, 64)
	if e != nil || !bytes.Equal(b[:6], []byte{0x7f, 'E', 'L', 'F', 2, 1}) || binary.LittleEndian.Uint16(b[18:]) != 183 {
		return errors.New("non-native executable")
	}
	return nil
}

func validateMountDestinations(root string, owner uint32, empty bool) error {
	for _, name := range []string{"boot", "proc", "sys", "dev", "run", ".debian"} {
		p := filepath.Join(root, name)
		st, e := os.Lstat(p)
		if e != nil {
			return e
		}
		if !st.IsDir() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != owner {
			return errors.New("unsafe root mount destination")
		}
		if name == ".debian" && empty {
			entries, e := os.ReadDir(p)
			if e != nil || len(entries) != 0 {
				return errors.New("fallback mount destination is occupied")
			}
		}
	}
	return nil
}
