package ledstatus

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeInstallerRejectsMissingCABeforeAnyWrite(t *testing.T) {
	if os.Getenv("UFI_LED_HARDWARE_TEST") != "1" {
		t.Skip("explicit native namespace test only")
	}
	script := os.Getenv("UFI_INSTALL_SCRIPT")
	if script == "" || os.Geteuid() != 0 {
		t.Fatal("native installer script and root operator required")
	}
	setup := `set -eu
mkdir -p /srv/ufi-alpine/root/etc /srv/ufi-alpine/root/usr/bin /srv/ufi-alpine/deploy
printf '3.24.4\n' >/srv/ufi-alpine/root/etc/alpine-release
for p in /srv/ufi-alpine/root/usr/bin/nmcli /srv/ufi-alpine/deploy/routerd /srv/ufi-alpine/deploy/alpine-init; do
    printf '#!/bin/sh\nexit 0\n' >"$p"
    chmod 755 "$p"
done
if /bin/sh /tmp/configure-root-script >/tmp/installer-output 2>&1; then
    echo 'missing CA was accepted'
    exit 1
fi
if [ -e /srv/ufi-alpine/root/usr/local/lib/ufi-router ]; then
    echo 'installer wrote a partial candidate before rejecting the missing CA'
    exit 1
fi
`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", "--die-with-parent", "--unshare-pid", "--unshare-ipc", "--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/etc", "--tmpfs", "/srv", "--tmpfs", "/tmp", "--ro-bind", script, "/tmp/configure-root-script", "--cap-drop", "ALL", "--", "/bin/sh", "-c", setup)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("missing-CA preflight did not protect the fresh root: %s %v", output, err)
	}
}

// This is explicitly gated because it changes actual GPIO lights, never radio
// state. It restores the prior values and excludes the storage LED entirely.
func TestNativeBoardPatterns(t *testing.T) {
	if os.Getenv("UFI_LED_HARDWARE_TEST") != "1" {
		t.Skip("explicit native LED test only")
	}
	if os.Geteuid() != 0 {
		t.Fatal("native test requires its root operator")
	}
	runtime := "/run/ufi-router-leds"
	if err := os.MkdirAll(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireLock(filepath.Join(runtime, "writer.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	d, err := NewDriver("/sys/class/leds")
	if err != nil {
		t.Fatal(err)
	}
	type saved struct{ trigger, brightness, on, off string }
	before := map[string]saved{}
	for _, name := range names {
		triggers, e := d.read(name, "trigger")
		if e != nil {
			t.Fatal(e)
		}
		active := ""
		for _, value := range strings.Fields(triggers) {
			if strings.HasPrefix(value, "[") {
				active = strings.Trim(value, "[]")
			}
		}
		if active == "" {
			t.Fatal("missing original LED trigger")
		}
		brightness, e := d.read(name, "brightness")
		if e != nil {
			t.Fatal(e)
		}
		on, _ := d.read(name, "delay_on")
		off, _ := d.read(name, "delay_off")
		before[name] = saved{active, brightness, on, off}
	}
	storagePath := "/sys/class/leds/mmc0::/trigger"
	storageBefore, err := os.ReadFile(storagePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, name := range names {
			old := before[name]
			brightness := old.brightness
			if old.trigger == "timer" {
				brightness = "1"
			}
			for _, attr := range [][2]string{{"trigger", "none"}, {"brightness", brightness}, {"trigger", old.trigger}} {
				if err := d.write(name, attr[0], attr[1]); err != nil {
					t.Error(err)
				}
			}
			if old.trigger == "timer" {
				if err := d.write(name, "delay_on", old.on); err != nil {
					t.Error(err)
				}
				if err := d.write(name, "delay_off", old.off); err != nil {
					t.Error(err)
				}
			}
		}
		storageAfter, err := os.ReadFile(storagePath)
		if err != nil || string(storageAfter) != string(storageBefore) {
			t.Error("storage LED trigger changed")
		}
	}()
	states := []State{{Off, On, Off, "local_ready"}, {Off, On, Pulse, "registered_without_data"}, {Off, On, On, "data_session_fixture"}, {Fast, Off, Off, "fault_fixture"}, {On, Slow, Off, "starting_fixture"}, {Off, Slow, Pulse, "working_fixture"}}
	for _, state := range states {
		if err := d.Apply(state); err != nil {
			t.Fatal(err)
		}
		for i, pattern := range []Pattern{state.Red, state.Green, state.Blue} {
			if !d.matches(names[i], pattern) {
				t.Fatalf("%s readback failed for %s", names[i], state.Reason)
			}
		}
		t.Logf("native readback: %s", state.Reason)
		time.Sleep(1200 * time.Millisecond)
	}
}
