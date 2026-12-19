package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func fixture(t *testing.T, root, name, data string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPowerAndUSBEvents(t *testing.T) {
	for _, message := range []string{
		"usb 1-1-port3: unable to enumerate USB device",
		"usb 1-1.3: device descriptor read/64, error -110",
		"Buffer I/O error on dev sda, logical block 1",
		"tcpc0: typec_detach, power role sink",
	} {
		if kernelEvent(message) == "" {
			t.Errorf("missing %q", message)
		}
	}
	for _, message := range []string{"usb 1-1.3: SerialNumber: PRIVATE", "wlan0: unrelated private payload", "random application message"} {
		if kernelEvent(message) != "" {
			t.Errorf("unexpected %q", message)
		}
	}
	ev := kernelEvent("mt6370_dump_register: VSYS = 4275mV, IBAT = 550mA;VBUS = 4850mV;other detail")
	if !strings.Contains(ev, "4850mV") || !strings.Contains(ev, "4275mV") || strings.Contains(ev, "other detail") {
		t.Fatal(ev)
	}
}

func TestSamplingReadsOnlyDeviceAttributes(t *testing.T) {
	root := t.TempDir()
	for path, value := range map[string]string{
		"proc/uptime": "150.23 48.21", "sys/class/power_supply/battery/temp": "335",
		"sys/bus/usb/devices/1-1/idVendor": "214b", "sys/bus/usb/devices/1-1/idProduct": "7260",
		"sys/bus/usb/devices/1-1/serial": "PRIVATE", "sys/block/sda/size": "976773168",
		"sys/devices/platform/charger/ADC_Charger_Voltage": "4768",
	} {
		fixture(t, root, path, value)
	}
	got, _ := json.Marshal(sample(root))
	s := string(got)
	for _, value := range []string{"335", "214b:7260", "976773168", "150.23", "4768"} {
		if !strings.Contains(s, value) {
			t.Fatal(s)
		}
	}
	if strings.Contains(s, "PRIVATE") {
		t.Fatal(s)
	}
}

func TestAbruptRecorderDeathAndNewBoot(t *testing.T) {
	if root := os.Getenv("VSMART_TRACE_FIXTURE"); root != "" {
		if err := capture(root, filepath.Join(root, "logs"), time.Minute); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Run("power_cut", func(t *testing.T) { checkInterrupted(t, os.Kill) })
	t.Run("shutdown_signal", func(t *testing.T) { checkInterrupted(t, syscall.SIGTERM) })
}

func TestFinishedCapturesArePrivateAndBounded(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "logs")
	fixture(t, root, "proc/sys/kernel/random/boot_id", "same-boot")
	fixture(t, root, "logs/owner-note", "keep")
	for i := 0; i < 6; i++ {
		if err := capture(root, dir, time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	names := matches(filepath.Join(dir, "capture-*.jsonl"))
	if len(names) != 4 {
		t.Fatalf("retained %d captures", len(names))
	}
	for _, name := range names {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("log permissions", err)
		}
	}
	if value(filepath.Join(dir, "owner-note")) != "keep" {
		t.Fatal("unexpected deletion")
	}
	if _, p, err := pending(dir); err != nil || p != "" {
		t.Fatal("completed run still pending", p, err)
	}
}

func checkInterrupted(t *testing.T, signal os.Signal) {
	root := t.TempDir()
	dir := filepath.Join(root, "logs")
	bootFile := "proc/sys/kernel/random/boot_id"
	fixture(t, root, bootFile, "first-boot")
	fixture(t, root, "proc/uptime", "10.00 5.00")
	child := exec.Command(os.Args[0], "-test.run=^TestAbruptRecorderDeathAndNewBoot$")
	child.Env = append(os.Environ(), "VSMART_TRACE_FIXTURE="+root)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			child.Process.Kill()
			child.Wait()
		}
	}()
	var logPath string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		names, _ := filepath.Glob(filepath.Join(dir, "capture-*.jsonl"))
		if len(names) == 1 {
			data, _ := os.ReadFile(names[0])
			if strings.Contains(string(data), `"kind":"sample"`) {
				logPath = names[0]
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if logPath == "" {
		t.Fatal("no durable initial sample")
	}
	if err := capture(root, dir, time.Millisecond); err == nil {
		t.Fatal("duplicate recorder started")
	}
	if err := child.Process.Signal(signal); err != nil {
		t.Fatal(err)
	}
	child.Wait()
	before, _ := os.ReadFile(logPath)
	if err := recoverBoot(root, dir); err != nil {
		t.Fatal(err)
	}
	unchanged, _ := os.ReadFile(logPath)
	if string(before) != string(unchanged) {
		t.Fatal("same boot misidentified as a restart")
	}
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{partial"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	fixture(t, root, bootFile, "second-boot")
	fixture(t, root, "proc/last_kmsg", "private unrelated log\nKernel panic - not syncing: fixture\n")
	if err := recoverBoot(root, dir); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(logPath)
	if !strings.HasPrefix(string(after), string(before)+"{partial\n{") || !strings.Contains(string(after), "second-boot") || !strings.Contains(string(after), "Kernel panic") || strings.Contains(string(after), "private unrelated") {
		t.Fatal(string(after))
	}
	if _, err := os.Stat(filepath.Join(dir, "pending")); !os.IsNotExist(err) {
		t.Fatal("pending recovery remained", err)
	}
	if err := recoverBoot(root, dir); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(logPath)
	if string(again) != string(after) {
		t.Fatal("duplicate recovery")
	}
	if err := capture(root, dir, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	prior, _ := os.ReadFile(logPath)
	if string(prior) != string(after) {
		t.Fatal("later capture overwrote evidence")
	}
}
