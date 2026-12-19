// Package bootroot owns only the explicit Alpine trial boot transaction.
package bootroot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const RootPARTUUID = "11111111-2222-4333-8444-555555555551"
const BootPARTUUID = "11111111-2222-4333-8444-555555555552"
const InitPath = "/usr/local/lib/ufi-router/alpine-init"
const ManifestName = "etc/ufi-router/alpine-root.json"

var RequiredFiles = []string{"etc/alpine-release", "bin/busybox", "sbin/init", "sbin/openrc", "lib/ld-musl-aarch64.so.1", "usr/local/lib/ufi-router/routerd", "usr/local/lib/ufi-router/alpine-init", "etc/init.d/ufi-router-helper", "etc/init.d/ufi-router-web", "etc/init.d/ufi-usb-gadget", "etc/init.d/ufi-firmware", "etc/init.d/ufi-management-firewall", "etc/ssh/sshd_config", "etc/NetworkManager/system-connections/ufi-usb.nmconnection", "etc/udev/rules.d/99-nm-usb0.rules"}

type Manifest struct {
	Version      string            `json:"version"`
	Architecture string            `json:"architecture"`
	Files        map[string]string `json:"files"`
}
type Layout struct {
	BootFile, StateDir, Target, Entry string
	Owner                             uint32
}
type Record struct {
	Phase       string `json:"phase"`
	FallbackSHA string `json:"fallback_sha256"`
	TrialSHA    string `json:"trial_sha256"`
	ManifestSHA string `json:"manifest_sha256"`
}

func DefaultLayout(old string) Layout {
	return Layout{BootFile: "/boot/extlinux/extlinux.conf", StateDir: filepath.Join(old, "var/lib/ufi-alpine"), Target: filepath.Join(old, "srv/ufi-alpine/root"), Entry: filepath.Join(old, "usr/local/lib/ufi-router/alpine-init"), Owner: 0}
}
func digest(b []byte) string { d := sha256.Sum256(b); return hex.EncodeToString(d[:]) }
func bounded(path string, limit int) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, int64(limit+1)))
	if len(b) > limit {
		return nil, errors.New("file exceeds limit")
	}
	return b, e
}
func decode(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

func TrialConfig(original []byte) ([]byte, error) {
	if len(original) > 8192 || bytes.ContainsAny(original, "\x00\r") {
		return nil, errors.New("invalid boot file")
	}
	lines := strings.Split(strings.TrimSuffix(string(original), "\n"), "\n")
	seen := map[string]bool{}
	for i, line := range lines {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if seen[f[0]] {
			return nil, errors.New("duplicate boot directive")
		}
		seen[f[0]] = true
		switch f[0] {
		case "linux":
			if len(f) != 2 || f[1] != "/vmlinuz" {
				return nil, errors.New("unexpected kernel")
			}
		case "fdt":
			if len(f) != 2 || f[1] != "/dtbs/qcom/msm8916-thwc-ufi001c.dtb" {
				return nil, errors.New("unexpected DTB")
			}
		case "append":
			roots := 0
			for _, v := range f[1:] {
				if strings.HasPrefix(v, "init=") || strings.HasPrefix(v, "rdinit=") {
					return nil, errors.New("init already configured")
				}
				if strings.HasPrefix(v, "root=") {
					roots++
					if v != "root=PARTUUID="+RootPARTUUID {
						return nil, errors.New("unexpected root")
					}
				}
			}
			if roots != 1 {
				return nil, errors.New("ambiguous root")
			}
			lines[i] = line + " init=" + InitPath
		default:
			return nil, errors.New("unexpected boot directive")
		}
	}
	if !seen["linux"] || !seen["fdt"] || !seen["append"] {
		return nil, errors.New("incomplete boot file")
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

// Follow Linux absolute symlinks relative to the supplied root, never the host root.
func Inside(root, path string) (string, error) {
	if filepath.IsAbs(path) || strings.Contains(path, "\x00") {
		return "", errors.New("invalid rooted path")
	}
	todo := strings.Split(path, "/")
	parts := []string{}
	links := 0
	for len(todo) > 0 {
		p := todo[0]
		todo = todo[1:]
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			if len(parts) == 0 {
				return "", errors.New("path escapes root")
			}
			parts = parts[:len(parts)-1]
			continue
		}
		name := filepath.Join(append([]string{root}, append(parts, p)...)...)
		st, e := os.Lstat(name)
		if e != nil {
			return "", e
		}
		if st.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 40 {
				return "", errors.New("symlink loop")
			}
			target, e := os.Readlink(name)
			if e != nil {
				return "", e
			}
			if filepath.IsAbs(target) {
				parts = nil
			}
			todo = append(strings.Split(target, "/"), todo...)
		} else {
			if len(todo) > 0 && !st.IsDir() {
				return "", errors.New("non-directory parent")
			}
			parts = append(parts, p)
		}
	}
	return filepath.Join(append([]string{root}, parts...)...), nil
}

func ValidateRoot(l Layout) (string, error) {
	if e := validateEstablishedRoot(l); e != nil {
		return "", e
	}
	if e := validateMountDestinations(l.Target, l.Owner, false); e != nil {
		return "", e
	}
	watchdog, e := Inside(l.Target, strings.TrimPrefix(InitPath, "/"))
	if e != nil {
		return "", e
	}
	if e = validateNativeExecutable(watchdog, l.Owner); e != nil {
		return "", e
	}
	st, e := os.Lstat(l.Target)
	if e != nil {
		return "", e
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != l.Owner {
		return "", errors.New("unowned root")
	}
	real, e := filepath.EvalSymlinks(l.Target)
	if e != nil || real != filepath.Clean(l.Target) {
		return "", errors.New("symlink root ancestor")
	}
	path, e := Inside(l.Target, ManifestName)
	if e != nil {
		return "", e
	}
	data, e := bounded(path, 65536)
	if e != nil {
		return "", e
	}
	var m Manifest
	if e = decode(data, &m); e != nil {
		return "", e
	}
	if m.Version != "3.24.4" || m.Architecture != "aarch64" || len(m.Files) > 256 {
		return "", errors.New("unexpected root manifest")
	}
	for _, p := range RequiredFiles {
		if len(m.Files[p]) != 64 {
			return "", fmt.Errorf("missing required file %s", p)
		}
	}
	for p, want := range m.Files {
		if filepath.Clean(p) != p || p == "." {
			return "", errors.New("noncanonical manifest path")
		}
		resolved, e := Inside(l.Target, p)
		if e != nil {
			return "", e
		}
		st, e := os.Stat(resolved)
		if e != nil {
			return "", e
		}
		if !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != l.Owner {
			return "", errors.New("unsafe manifest file")
		}
		f, e := os.Open(resolved)
		if e != nil {
			return "", e
		}
		h := sha256.New()
		_, e = io.Copy(h, f)
		f.Close()
		if e != nil || hex.EncodeToString(h.Sum(nil)) != want {
			return "", fmt.Errorf("root hash mismatch: %s", p)
		}
	}
	release, e := bounded(filepath.Join(l.Target, "etc/alpine-release"), 128)
	if e != nil || string(release) != "3.24.4\n" {
		return "", errors.New("root release mismatch")
	}
	return digest(data), nil
}

func atomicFile(path string, data []byte, mode os.FileMode) error {
	if st, e := os.Lstat(path); e == nil && !st.Mode().IsRegular() {
		return errors.New("target is not a regular file")
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".ufi-trial-")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if e = f.Chmod(mode); e == nil {
		_, e = f.Write(data)
	}
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	if e = os.Rename(name, path); e != nil {
		return e
	}
	dir, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer dir.Close()
	return dir.Sync()
}
func locked(l Layout, fn func() error) error {
	if e := os.MkdirAll(l.StateDir, 0700); e != nil {
		return e
	}
	st, e := os.Lstat(l.StateDir)
	if e != nil {
		return e
	}
	real, e := filepath.EvalSymlinks(l.StateDir)
	if e != nil || real != filepath.Clean(l.StateDir) || !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != l.Owner {
		return errors.New("unowned state")
	}
	f, e := os.OpenFile(filepath.Join(l.StateDir, "lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		return e
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}
func writeRecord(l Layout, r Record) error {
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	return atomicFile(filepath.Join(l.StateDir, "trial.json"), append(b, '\n'), 0600)
}
func ReadRecord(l Layout) (Record, error) {
	var r Record
	b, e := bounded(filepath.Join(l.StateDir, "trial.json"), 16384)
	if e != nil {
		return r, e
	}
	e = decode(b, &r)
	if e == nil && (len(r.TrialSHA) != 64 || len(r.FallbackSHA) != 64 || len(r.ManifestSHA) != 64) {
		e = errors.New("invalid trial record")
	}
	return r, e
}

func PrepareTrial(l Layout) (Record, error) {
	var r Record
	e := locked(l, func() error {
		if _, e := os.Lstat(filepath.Join(l.StateDir, "trial.json")); !os.IsNotExist(e) {
			return errors.New("trial already exists")
		}
		manifest, e := ValidateRoot(l)
		if e != nil {
			return e
		}
		original, e := bounded(l.BootFile, 8192)
		if e != nil {
			return e
		}
		trial, e := TrialConfig(original)
		if e != nil {
			return e
		}
		r = Record{Phase: "prepared", FallbackSHA: digest(original), TrialSHA: digest(trial), ManifestSHA: manifest}
		if e = atomicFile(filepath.Join(l.StateDir, "fallback.conf"), original, 0600); e != nil {
			return e
		}
		if e = atomicFile(filepath.Join(l.StateDir, "trial.conf"), trial, 0600); e != nil {
			return e
		}
		return writeRecord(l, r)
	})
	return r, e
}
func ActivateTrial(l Layout) error {
	return locked(l, func() error {
		r, e := ReadRecord(l)
		if e != nil {
			return e
		}
		if r.Phase != "prepared" {
			return errors.New("trial not prepared")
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
		manifest, e := ValidateRoot(l)
		if e != nil || manifest != r.ManifestSHA {
			return errors.New("prepared root changed")
		}
		b, e := bounded(l.BootFile, 8192)
		if e != nil || digest(b) != r.FallbackSHA {
			return errors.New("active boot changed")
		}
		trial, e := bounded(filepath.Join(l.StateDir, "trial.conf"), 8192)
		if e != nil || digest(trial) != r.TrialSHA {
			return errors.New("trial boot changed")
		}
		r.Phase = "armed"
		if e = writeRecord(l, r); e != nil {
			return e
		}
		return atomicFile(l.BootFile, trial, 0644)
	})
}
func ConfirmTrial(l Layout) error {
	return locked(l, func() error {
		r, e := ReadRecord(l)
		if e != nil {
			return e
		}
		if r.Phase != "booting" {
			return errors.New("trial not armed")
		}
		b, e := bounded(l.BootFile, 8192)
		if e != nil || digest(b) != r.TrialSHA {
			return errors.New("active trial changed")
		}
		m, e := ValidateRoot(l)
		if e != nil || m != r.ManifestSHA {
			return errors.New("trial root changed")
		}
		r.Phase = "confirmed"
		return writeRecord(l, r)
	})
}
func RecoverTrial(l Layout) error {
	return recoverTrial(l, false)
}

func recoverTrial(l Layout, allowConfirmed bool) error {
	return locked(l, func() error {
		r, e := ReadRecord(l)
		if e != nil {
			return e
		}
		if r.Phase != "armed" && r.Phase != "booting" && !(allowConfirmed && r.Phase == "confirmed") {
			return errors.New("trial not armed")
		}
		fallback, e := verifiedFallback(l, r)
		if e != nil {
			return e
		}
		current, e := bounded(l.BootFile, 8192)
		if e != nil || (digest(current) != r.TrialSHA && digest(current) != r.FallbackSHA) {
			return errors.New("unrelated active boot change")
		}
		if e = atomicFile(l.BootFile, fallback, 0644); e != nil {
			return e
		}
		r.Phase = "rolled_back"
		return writeRecord(l, r)
	})
}

func verifiedFallback(l Layout, r Record) ([]byte, error) {
	b, e := bounded(filepath.Join(l.StateDir, "fallback.conf"), 8192)
	if e != nil || digest(b) != r.FallbackSHA {
		return nil, errors.New("fallback checksum mismatch")
	}
	if _, e = TrialConfig(b); e != nil {
		return nil, e
	}
	return b, nil
}

func validateEarlyEntry(l Layout) error {
	if e := validateNativeExecutable(l.Entry, l.Owner); e != nil {
		return e
	}
	real, e := filepath.EvalSymlinks(l.Entry)
	if e != nil || real != filepath.Clean(l.Entry) {
		return errors.New("symlink early entry")
	}
	staged, e := Inside(l.Target, strings.TrimPrefix(InitPath, "/"))
	if e != nil {
		return e
	}
	a, e := bounded(l.Entry, 16*1024*1024)
	if e != nil {
		return e
	}
	b, e := bounded(staged, 16*1024*1024)
	if e != nil {
		return e
	}
	if !bytes.Equal(a, b) {
		return errors.New("early entry differs from verified staged watchdog")
	}
	return nil
}

func MarkBooting(l Layout) error {
	return locked(l, func() error {
		r, e := ReadRecord(l)
		if e != nil {
			return e
		}
		if r.Phase != "armed" {
			return errors.New("trial already attempted")
		}
		if e = VerifyActive(l, false); e != nil {
			return e
		}
		r.Phase = "booting"
		return writeRecord(l, r)
	})
}
