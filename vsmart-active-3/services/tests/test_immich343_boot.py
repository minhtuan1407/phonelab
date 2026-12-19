"""Boot the controller with a virtual clock. No real system or block devices."""
from pathlib import Path
import os
import subprocess
import tempfile
import unittest

NATIVE = Path(__file__).resolve().parents[1] / "native"
BOOT = "11111111-2222-4333-8444-556677889903"
OLD = "11111111-2222-4333-8444-556677889904"


class Startup(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.v = Path(temp.name)
        self.r = self.v / "immich343-20261218"
        for d in ("run", "private", "logs"):
            (self.r / d).mkdir(parents=True, mode=0o700)
        self.r.chmod(0o700)
        self.bin = self.v / "bin"
        self.bin.mkdir()
        (self.v / "config").mkdir()
        for f in ("camera-paused", "hdd-maintenance", "immich-paused"):
            (self.v / "config" / f).touch()
        for f in (".owner", ".live-343", ".pool-20261218"):
            (self.r / f).touch()
        self.write("private/autostart", OLD)
        self.write("boot", BOOT)
        self.write("uptime", "456.12 0")
        self.write("role", "host")
        (self.r / "events").touch()
        self.write("actions", "")
        self.write("network", "up")
        self.write("namespace", "ok")
        self.cmd("sleep", """read up rest < uptime
now=$((${up%.*}+$1))
test "$now" -lt 1200 || exit 99
echo "$now.00 0" >uptime
. ./actions
""")
        self.cmd("getprop", """case "$1" in
ro.product.device) echo coconut;;
ro.adb.secure) echo 1;;
sys.user.0.ce_available) echo true;;
*) exit 1;;
esac""")
        self.cmd("boot-power.sh", 'test ! -f "bad-$1"')
        self.cmd("box", 'case "$1" in sync) exit 0 ;; *) exec "$@";; esac')
        self.cmd("id", 'echo 0')
        self.cmd("readlink", """case "$1" in
/proc/1/ns/mnt) echo ok;;
/proc/self/ns/mnt) cat namespace;;
*) exec /usr/bin/readlink "$@";;
esac""")
        self.cmd("ip", """test "$(cat network)" = up || exit 1
case "$*" in
 *route*) echo '10.77.0.0/16 dev tun0 scope link';;
 *) echo '5: wlan0    inet 192.168.50.55/24'; echo '8: tun0    inet 10.77.0.12/32';;
esac""")
        self.cmd("stat", """if [ "$1" = -c ] && [ "$2" = %a:%u ]; then
    case "$3" in *autostart) echo 600:0;; *) echo 700:0;; esac
else exec /usr/bin/stat "$@";fi""")
        for name in ("sda", "sdb"):
            (self.r / "block" / name / (name + "1")).mkdir(parents=True)
            (self.r / "block" / name / (name + "1") / "size").touch()
        self.env = dict(os.environ, PATH=str(self.bin) + ":/bin:/usr/bin")
        self.cmd("immich343-runtime.sh", '''
event() {
    echo "$*" >>events
    if test -e "fault-$1"; then return 91; fi
    if test -e "dip-$1"; then touch bad-power; fi
}
identify() { event identify; }
preflight() { event preflight; }
protect() { event protect "$1"; }
audit_ro() { event audit "$1"; }
prepare_private() { event private; }
recover_local() { event recover; }
catalog() { event catalog; }
close_ro() { event close "$1"; }
activate() { event write "$1"; }
merge_pool() { event merge; }
prove_pool() { event prove; }
start_app() { event app; }
publish() { event https; }
''')
        self.script = self.bin / "immich343-boot.sh"
        source = NATIVE / self.script.name
        if source.is_file():
            src = source.read_text()
            for before, after in [
                ("/data/vsmart-native", str(self.v)),
                ("/data/adb/magisk/busybox", str(self.bin / "box")),
                ("/proc/sys/kernel/random/boot_id", str(self.r / "boot")),
                ("/proc/uptime", str(self.r / "uptime")),
                ("/sys/class/dual_role_usb/dual-role-type_c_port0/data_role", str(self.r / "role")),
                ("/sys/block", str(self.r / "block")),
                ("/system/bin/sh", "/bin/sh"),
            ]:
                src = src.replace(before, after)
            self.script.write_text(src)

    def write(self, rel, text):
        (self.r / rel).write_text(text + "\n")

    def cmd(self, name, src):
        path = self.bin / name
        path.write_text("#!/bin/sh\n" + src + "\n")
        path.chmod(0o700)

    def boot(self, action="boot", ok=True):
        self.assertTrue(self.script.is_file(), "no boot controller for the current Immich release")
        cmd = [os.environ.get("TEST_ANDROID_SHELL", "/bin/sh"), str(self.script), action]
        result = subprocess.run(cmd, cwd=self.r, env=self.env,
                                capture_output=True, text=True, timeout=5)
        self.assertEqual(result.returncode == 0, ok, result.stderr + result.stdout)
        return result.stdout

    def events(self):
        return (self.r / "events").read_text().splitlines()

    def test_only_publish_after_both_checked_and_private_app_healthy(self):
        self.boot()
        self.assertEqual(self.events(), [
            "preflight", "protect Blue", "protect Black", "audit Blue", "audit Black",
            "private", "recover", "catalog", "close Blue", "close Black",
            "write Blue", "write Black", "merge", "prove", "app", "prove", "https",
        ])
        self.assertIn("online", self.boot("status"))
        self.assertFalse((self.r / "run/boot-incomplete").exists())
        self.boot()
        self.assertEqual(self.events().count("https"), 1)

    def test_no_start_on_installation_boot_or_on_opt_out(self):
        self.write("private/autostart", BOOT)
        self.boot()
        self.assertIn("armed", self.boot("status"))
        (self.r / "private/autostart").unlink()
        self.boot()
        self.assertIn("disabled", self.boot("status"))
        self.assertEqual(self.events(), [])

    def test_opted_in_monitor_starts_after_publish_and_can_attach_without_restarting(self):
        self.write("private/reconnect.sha256", "operator approved")
        self.cmd("immich343-reconnect.sh", 'watch_online(){ event watch; }')
        self.boot()
        self.assertEqual(self.events()[-2:], ["https", "watch"])
        self.boot("watch")
        self.assertEqual(self.events().count("app"), 1)
        self.assertEqual(self.events().count("watch"), 2)
        self.write(".boot-paused", "")
        self.boot("watch", ok=False)
        self.assertEqual(self.events().count("watch"), 2)

    def test_no_monitor_on_failed_boot(self):
        self.write("private/reconnect.sha256", "operator approved")
        self.cmd("immich343-reconnect.sh", 'watch_online(){ event watch; }')
        self.write("fault-https", "")
        self.boot(ok=False)
        self.boot("watch", ok=False)
        self.assertNotIn("watch", self.events())

    def test_status_does_not_claim_an_exited_watcher_is_live(self):
        self.write("private/reconnect.sha256", "enabled")
        self.write("run/immich-reconnect.state", f"{BOOT} watching old")
        self.write("run/immich-reconnect.lock", "")
        self.assertIn("monitor not running", self.boot("status"))
        self.write("run/immich-reconnect.state", f"{BOOT} review catalog")
        self.assertIn("review catalog", self.boot("status"))

    def test_operator_controls_and_legacy_holds_cannot_be_bypassed(self):
        for f in (".no-uploads", ".no-public", ".boot-paused"):
            with self.subTest(flag=f):
                self.write(f, "")
                self.boot(ok=False)
                self.assertFalse(self.events())
                (self.r / f).unlink()
        (self.v / "config/camera-paused").unlink()
        self.boot(ok=False)
        self.assertFalse(self.events())

    def test_wrong_namespace_cannot_start(self):
        self.write("namespace", "other")
        self.boot(ok=False)
        self.assertFalse(self.events())

    def test_wait_for_second_disk_network_and_continuous_power(self):
        (self.r / "block/sdb").rename(self.r / "missing")
        self.write("network", "down")
        self.write("role", "device")
        self.write("actions", """if test "$now" -ge 480 && [ -d missing ]; then mv missing block/sdb; fi
if test "$now" -ge 490; then echo host >role; fi
if test "$now" -ge 500; then echo up >network; fi
if test "$now" -ge 515 && test "$now" -lt 530;then touch bad-power
elif test -e bad-power; then mv bad-power restored; fi
""")
        self.boot()
        # Losing charging while waiting for USB requires another five minutes.
        self.assertGreaterEqual(float((self.r / "uptime").read_text().split()[0]), 830)
        self.assertEqual(self.events().count("app"), 1)

    def test_pause_or_missing_power_while_waiting_never_touches_drives(self):
        self.write("bad-power", "")
        self.write("actions", 'if [ "$now" -gt 520 ];then touch .boot-paused;fi')
        self.boot(ok=False)
        self.assertFalse(self.events())

    def test_unfinished_previous_boot_blocks_repeated_mount(self):
        (self.r / "run/boot-incomplete").mkdir()
        self.boot(ok=False)
        self.assertIn("review", self.boot("status"))
        self.assertFalse(self.events())

    def test_failure_before_write_preserves_incomplete_marker_and_no_retry(self):
        self.write("fault-catalog", "")
        self.boot(ok=False)
        self.assertIn("catalog", self.boot("status"))
        self.assertTrue((self.r / "run/boot-incomplete").is_dir())
        self.assertFalse(any(e.startswith("write") for e in self.events()))
        self.write("boot", "f" + BOOT[1:])
        (self.r / "fault-catalog").unlink()
        self.boot(ok=False)
        self.assertEqual(self.events().count("catalog"), 1)

    def test_power_drop_after_verification_forbids_writes(self):
        self.write("dip-catalog", "")
        self.boot(ok=False)
        self.assertFalse(any(e.startswith("write") for e in self.events()))
        self.assertNotIn("app", self.events())

    def test_incomplete_earlier_check_blocks_start_even_if_interrupt_was_not_logged(self):
        (self.r / "run/boot-incomplete").mkdir()
        self.boot(ok=False)
        self.assertFalse(self.events())
        self.assertTrue((self.r / "run/boot-incomplete").exists())

    def test_private_process_readiness_never_unlocks_network_after_power_dip(self):
        self.write("dip-app", "")
        self.boot(ok=False)
        self.assertIn("app", self.events())
        self.assertNotIn("https", self.events())

    def test_no_api_or_https_on_incomplete_pool(self):
        self.write("fault-merge", "")
        self.boot(ok=False)
        self.assertNotIn("app", self.events())
        self.assertNotIn("https", self.events())

    def test_bad_app_never_opens_proxy(self):
        self.write("fault-app", "")
        self.boot(ok=False)
        self.assertNotIn("https", self.events())
