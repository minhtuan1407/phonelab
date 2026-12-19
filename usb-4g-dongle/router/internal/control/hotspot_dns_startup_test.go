package control

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDNSStartupHookNeverBlocksNetworkManagerAndClearsOldReceipt(t *testing.T) {
	source, err := os.ReadFile("../../deploy/openrc/networkmanager-dns-pre")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"success", "failure", "missing"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			receipt := filepath.Join(dir, "receipt")
			generator := filepath.Join(dir, "generator")
			if err := os.WriteFile(receipt, []byte("previous receipt"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode != "missing" {
				code := "#!/bin/sh\nexit 0\n"
				if mode == "failure" {
					code = "#!/bin/sh\nexit 1\n"
				}
				if err := os.WriteFile(generator, []byte(code), 0700); err != nil {
					t.Fatal(err)
				}
			}
			// Remap only the OS file/executable boundaries. Execute the real hook.
			script := strings.ReplaceAll(string(source), "/run/ufi-router-hotspot-dns.receipt", receipt)
			script = strings.ReplaceAll(script, "/usr/local/lib/ufi-router/hotspot-dns", generator)
			hook := filepath.Join(dir, "hook")
			if err := os.WriteFile(hook, []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("/bin/sh", "-c", `eerror(){ printf 'reported failure\n'; }; . "$1"; start_pre && printf 'NetworkManager may start\n'`, "sh", hook).CombinedOutput()
			if err != nil || !strings.Contains(string(out), "NetworkManager may start") {
				t.Fatal("USB/NM blocked", string(out), err)
			}
			if mode != "success" && !strings.Contains(string(out), "reported failure") {
				t.Fatal("generation failure hidden")
			}
			if _, err := os.Stat(receipt); !os.IsNotExist(err) {
				t.Fatal("stale receipt survived generator failure", err)
			}
		})
	}
}
