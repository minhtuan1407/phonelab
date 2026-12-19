package bootroot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const original = "linux /vmlinuz\nfdt /dtbs/qcom/msm8916-thwc-ufi001c.dtb\nappend earlycon root=PARTUUID=11111111-2222-4333-8444-555555555551 console=ttyMSM0,115200 no_framebuffer=true rw rootwait\n"

func hash(b []byte) string { d := sha256.Sum256(b); return hex.EncodeToString(d[:]) }
func nativeELF() []byte {
	b := make([]byte, 64)
	copy(b, []byte{0x7f, 'E', 'L', 'F', 2, 1})
	binary.LittleEndian.PutUint16(b[18:], 183)
	return b
}
func write(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmedBootAllowsAlpinePackageUpdatesButChecksNativeInitAndLoader(t *testing.T) {
	l := fixture(t)
	PrepareTrial(l)
	ActivateTrial(l)
	MarkBooting(l)
	ConfirmTrial(l)
	elf := make([]byte, 64)
	copy(elf, []byte{0x7f, 'E', 'L', 'F', 2, 1})
	binary.LittleEndian.PutUint16(elf[18:], 183)
	for _, p := range []string{"bin/busybox", "sbin/init", "sbin/openrc", "lib/ld-musl-aarch64.so.1"} {
		write(t, filepath.Join(l.Target, p), elf)
		os.Chmod(filepath.Join(l.Target, p), 0755)
	}
	write(t, filepath.Join(l.Target, "etc/alpine-release"), []byte("3.24.5\n"))
	if err := VerifyActive(l, true); err != nil {
		t.Fatal("ordinary package update invalidated confirmed boot", err)
	}
	elf[18] = 62
	write(t, filepath.Join(l.Target, "sbin/init"), elf)
	os.Chmod(filepath.Join(l.Target, "sbin/init"), 0755)
	if VerifyActive(l, true) == nil {
		t.Fatal("wrong architecture init accepted")
	}
}

func TestExpiredTrialRestoresVerifiedDebianBeforeRestart(t *testing.T) {
	l := fixture(t)
	PrepareTrial(l)
	ActivateTrial(l)
	MarkBooting(l)
	restarted := false
	err := WatchTrial(context.Background(), l, time.Millisecond, func() error {
		restarted = true
		b, _ := os.ReadFile(l.BootFile)
		if string(b) != original {
			t.Fatal("restart before fallback restoration")
		}
		return nil
	})
	if err != nil || !restarted {
		t.Fatal("trial did not recover", err)
	}
}

func TestConfirmedTrialExitsAndBadFallbackNeverRestarts(t *testing.T) {
	l := fixture(t)
	PrepareTrial(l)
	ActivateTrial(l)
	MarkBooting(l)
	ConfirmTrial(l)
	restart := func() error { t.Fatal("unsafe restart"); return nil }
	if err := WatchTrial(context.Background(), l, time.Millisecond, restart); err != nil {
		t.Fatal(err)
	}
	l = fixture(t)
	PrepareTrial(l)
	ActivateTrial(l)
	MarkBooting(l)
	write(t, filepath.Join(l.StateDir, "fallback.conf"), []byte("corrupt"))
	if WatchTrial(context.Background(), l, time.Millisecond, restart) == nil {
		t.Fatal("bad fallback ignored")
	}
}
func fixture(t *testing.T) Layout {
	t.Helper()
	b := t.TempDir()
	l := Layout{BootFile: filepath.Join(b, "boot/extlinux.conf"), StateDir: filepath.Join(b, "state"), Target: filepath.Join(b, "alpine"), Owner: uint32(os.Getuid())}
	l.Entry = filepath.Join(b, "early-init")
	write(t, l.Entry, nativeELF())
	os.Chmod(l.Entry, 0755)
	for _, p := range []string{"boot", "proc", "sys", "dev", "run", ".debian"} {
		os.MkdirAll(filepath.Join(l.Target, p), 0755)
	}
	write(t, l.BootFile, []byte(original))
	m := Manifest{Version: "3.24.4", Architecture: "aarch64", Files: map[string]string{}}
	for _, p := range RequiredFiles {
		data := []byte("fixture " + p)
		if p == "etc/alpine-release" {
			data = []byte("3.24.4\n")
		}
		native := p == "sbin/init" || p == "sbin/openrc" || p == "bin/busybox" || p == "lib/ld-musl-aarch64.so.1" || p == "usr/local/lib/ufi-router/alpine-init"
		if native {
			data = nativeELF()
		}
		write(t, filepath.Join(l.Target, p), data)
		if native {
			os.Chmod(filepath.Join(l.Target, p), 0755)
		}
		m.Files[p] = hash(data)
	}
	data, _ := json.Marshal(m)
	write(t, filepath.Join(l.Target, ManifestName), data)
	return l
}

func TestMissingOrCorruptedSavedFallbackCannotActivate(t *testing.T) {
	for _, missing := range []bool{true, false} {
		l := fixture(t)
		if _, err := PrepareTrial(l); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(l.StateDir, "fallback.conf")
		if missing {
			os.Remove(p)
		} else {
			write(t, p, []byte("corrupt"))
		}
		if ActivateTrial(l) == nil {
			t.Fatal("armed without a verified saved fallback")
		}
		b, _ := os.ReadFile(l.BootFile)
		r, _ := ReadRecord(l)
		if string(b) != original || r.Phase != "prepared" {
			t.Fatal("failed activation changed boot/state")
		}
	}
}

func TestFallbackDamageAfterActivationCannotBeginNativeTrial(t *testing.T) {
	l := fixture(t)
	PrepareTrial(l)
	ActivateTrial(l)
	write(t, filepath.Join(l.StateDir, "fallback.conf"), []byte("corrupt"))
	if MarkBooting(l) == nil {
		t.Fatal("began trial without a fallback")
	}
	r, _ := ReadRecord(l)
	if r.Phase != "armed" {
		t.Fatal("record changed")
	}
}

func TestActivationRechecksNativeExecutablesAndMountTargets(t *testing.T) {
	for _, change := range []func(Layout){
		func(l Layout) { os.Chmod(filepath.Join(l.Target, "bin/busybox"), 0644) },
		func(l Layout) { os.Remove(filepath.Join(l.Target, "usr/local/lib/ufi-router/alpine-init")) },
		func(l Layout) { os.Remove(l.Entry) },
		func(l Layout) { os.Chmod(l.Entry, 0644) },
		func(l Layout) { b := nativeELF(); b[18] = 62; write(t, l.Entry, b); os.Chmod(l.Entry, 0755) },
		func(l Layout) {
			os.Remove(filepath.Join(l.Target, "boot"))
			write(t, filepath.Join(l.Target, "boot"), []byte("blocked"))
		},
	} {
		t.Run("invalid entry", func(t *testing.T) {
			l := fixture(t)
			if _, err := PrepareTrial(l); err != nil {
				t.Fatal(err)
			}
			change(l)
			if ActivateTrial(l) == nil {
				t.Fatal("invalid native entry/mount target activated")
			}
			b, _ := os.ReadFile(l.BootFile)
			r, _ := ReadRecord(l)
			if string(b) != original || r.Phase != "prepared" {
				t.Fatal("failed activation changed boot/state")
			}
		})
	}
}

func TestMatchingHashDoesNotMakeAnotherArchitectureNative(t *testing.T) {
	l := fixture(t)
	p := filepath.Join(l.Target, "sbin/init")
	b := nativeELF()
	b[18] = 62
	write(t, p, b)
	os.Chmod(p, 0755)
	manifestPath := filepath.Join(l.Target, ManifestName)
	raw, _ := os.ReadFile(manifestPath)
	var m Manifest
	json.Unmarshal(raw, &m)
	m.Files["sbin/init"] = hash(b)
	raw, _ = json.Marshal(m)
	write(t, manifestPath, raw)
	if _, err := PrepareTrial(l); err == nil {
		t.Fatal("matching hash accepted non-native init")
	}
}

func TestPrepareDoesNotActivateAndTrialPreservesWorkingBootArguments(t *testing.T) {
	l := fixture(t)
	r, err := PrepareTrial(l)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(l.BootFile)
	if string(b) != original {
		t.Fatal("prepare changed active boot")
	}
	trial, err := TrialConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(trial), "init=/usr/local/lib/ufi-router/alpine-init") || !bytes.Contains(trial, []byte("console=ttyMSM0,115200 no_framebuffer=true rw rootwait")) || r.Phase != "prepared" {
		t.Fatal("trial changed unrelated boot behavior")
	}
	if err = ActivateTrial(l); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(l.BootFile)
	if !bytes.Equal(b, trial) {
		t.Fatal("activation not installed")
	}
	if err = RecoverTrial(l); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(l.BootFile)
	if string(b) != original {
		t.Fatal("fallback not restored")
	}
}

func TestBootParserRefusesUnexpectedKernelRootOrExistingInit(t *testing.T) {
	for _, s := range []string{
		original + "append dangerous\n", strings.Replace(original, "/vmlinuz", "/other", 1), strings.Replace(original, "ufi001c.dtb", "other.dtb", 1), strings.Replace(original, RootPARTUUID, "other", 1), strings.TrimSpace(original) + " init=/bad\n", strings.Repeat("x", 8193),
	} {
		if _, err := TrialConfig([]byte(s)); err == nil {
			t.Fatalf("accepted ambiguous boot: %q", s)
		}
	}
}

func TestIncompleteEscapedOrModifiedRootCannotArmBoot(t *testing.T) {
	for _, change := range []func(Layout){
		func(l Layout) { os.Remove(filepath.Join(l.Target, ManifestName)) },
		func(l Layout) { os.WriteFile(filepath.Join(l.Target, "bin/busybox"), []byte("corrupt"), 0755) },
		func(l Layout) {
			os.Remove(filepath.Join(l.Target, "bin/busybox"))
			os.Symlink("/etc/passwd", filepath.Join(l.Target, "bin/busybox"))
		},
		func(l Layout) { os.Rename(l.Target, l.Target+"-real"); os.Symlink(l.Target+"-real", l.Target) },
	} {
		t.Run("invalid root", func(t *testing.T) {
			l := fixture(t)
			change(l)
			if _, err := PrepareTrial(l); err == nil {
				t.Fatal("unsafe root prepared")
			}
			b, _ := os.ReadFile(l.BootFile)
			if string(b) != original {
				t.Fatal("unsafe root changed boot")
			}
		})
	}
}

func TestRecoveryRefusesUnverifiedFallbackAndUnrelatedBootChanges(t *testing.T) {
	l := fixture(t)
	if _, err := PrepareTrial(l); err != nil {
		t.Fatal(err)
	}
	if err := ActivateTrial(l); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(l.StateDir, "fallback.conf"), []byte("corrupt"))
	if RecoverTrial(l) == nil {
		t.Fatal("restored unverified fallback")
	}
	write(t, filepath.Join(l.StateDir, "fallback.conf"), []byte(original))
	write(t, l.BootFile, []byte("unrelated edit"))
	if RecoverTrial(l) == nil {
		t.Fatal("overwrote unrelated boot")
	}
	b, _ := os.ReadFile(l.BootFile)
	if string(b) != "unrelated edit" {
		t.Fatal("unrelated edit lost")
	}
}

func TestConfirmRequiresActivatedCompleteRootAndDisarmsRecovery(t *testing.T) {
	l := fixture(t)
	PrepareTrial(l)
	if ConfirmTrial(l) == nil {
		t.Fatal("unactivated trial confirmed")
	}
	if err := ActivateTrial(l); err != nil {
		t.Fatal(err)
	}
	if err := MarkBooting(l); err != nil {
		t.Fatal(err)
	}
	if err := ConfirmTrial(l); err != nil {
		t.Fatal(err)
	}
	if RecoverTrial(l) == nil {
		t.Fatal("confirmed root automatically reverted")
	}
	r, err := ReadRecord(l)
	if err != nil || r.Phase != "confirmed" {
		t.Fatal("confirmation not durable")
	}
}

func TestBootAttemptIsDurableAndCannotBeRepeatedUnconfirmed(t *testing.T) {
	l := fixture(t)
	PrepareTrial(l)
	ActivateTrial(l)
	if ConfirmTrial(l) == nil {
		t.Fatal("confirmed before native boot began")
	}
	if err := MarkBooting(l); err != nil {
		t.Fatal(err)
	}
	if MarkBooting(l) == nil {
		t.Fatal("repeated unconfirmed startup")
	}
	r, err := ReadRecord(l)
	if err != nil || r.Phase != "booting" {
		t.Fatal("attempt not durable")
	}
	if err = RecoverTrial(l); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(l.BootFile)
	if string(b) != original {
		t.Fatal("prior failed attempt did not restore Debian")
	}
}
