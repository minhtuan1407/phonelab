"""Run the reconnect supervisor against RAM fixtures, never a live server."""
import hashlib
import fcntl
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

NATIVE = Path(__file__).resolve().parents[1] / "native"
BOOT = "11111111-2222-4333-8444-556677889903"
SHELL = os.environ.get("TEST_ANDROID_SHELL", "/bin/sh")


class Reconnect(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = d = Path(tmp.name)
        for folder in ("private", "run", "logs", "devices", "block", "root/edge/etc/caddy"):
            (d / folder).mkdir(parents=True)
        self.write("uptime", "1000.05 0.0")
        (d / "events").touch()
        self.write("changes", ":")
        self.write("run/immich-boot.state", f"{BOOT} online complete")
        self.write("run/app-" + BOOT + ".pid", "321")
        pins = []
        for mode in ("hold05", "direct05"):
            path = "root/edge/etc/caddy/" + mode + ".Caddyfile"
            self.write(path, mode)
            pins.append(hashlib.sha256((d / path).read_bytes()).hexdigest())
        self.write("private/reconnect.sha256", " ".join(pins))
        (d / "private/reconnect.sha256").chmod(0o600)
        for name, dev in (("sda", "8:1"), ("sdb", "8:17")):
            (d / "block" / name / "device").mkdir(parents=True)
            (d / "block" / name / (name + "1")).mkdir()
            self.write("block/" + name + "/" + name + "1/dev", dev)
            self.write("block/" + name + "/device/ioerr_cnt", "0x0")
            self.write("block/" + name + "/device/state", "running")
            self.write("block/" + name + "/stat", "1 0 0 0 0 0 0 0 0 0 0")
            self.write("devices/" + name + "1", "")
        self.mounts = f"""41 30 8:1 / {d}/data/Blue rw,noatime shared:3 - fuseblk {d}/devices/sda1 rw
42 30 8:17 / {d}/data/Black rw,noatime shared:4 - fuseblk {d}/devices/sdb1 rw
43 30 0:38 / {d}/data/Pool rw,noatime shared:5 - fuse.mergerfs Immich rw
44 30 0:38 / {d}/root/app/usr/src/app/upload rw,noatime shared:5 - fuse.mergerfs Immich rw"""
        self.write("mountinfo", self.mounts)
        self.write("remounted", self.mounts)
        self.write("box", r'''#!/bin/sh
case "$1" in
  sleep)
    read up rest <uptime
    now=$((${up%.*}+$2))
    test "$now" -lt 4000 || exit 98
    echo "$now.0 0" >uptime
    . ./changes;;
  sync) exit 0;;
  awk|stat|flock|grep) exec "$@";;
  umount)
    test ! -e powerbad || echo "unsafe unmount" >>events
    echo "umount ${2##*/}" >>events
    test ! -f busy || exit 5
    awk -v t="$2" '$5!=t' mountinfo >new && mv new mountinfo;;
  *) echo "Unexpected applet $1" >&2; exit 99;;
esac''')
        (d / "box").chmod(0o700)
        # Rewrite external interfaces. Keep the real instance() fingerprint.
        for file in ("immich343-runtime.sh", "immich343-reconnect.sh"):
            if not (NATIVE / file).exists():
                continue
            source = (NATIVE / file).read_text()
            for old, new in (("/sys/block", "block"), ("/dev/block", "devices"),
                             ("/proc/1/mountinfo", "mountinfo"), ("/proc/uptime", "uptime"),
                             ("/proc", "proc")):
                source = source.replace(old, str(d / new))
            # A mock PID must never be signalled on the workstation.
            source = source.replace('kill -TERM ', 'signal_fixture -TERM ')
            source = source.replace('test -b "$part"', 'test -f "$part"').replace(
                'test -b "$whole"', 'test -f "$whole"')
            self.write(file, source)
        self.prefix = r'''set -eu
R=$PWD V=$PWD D=$PWD A=$PWD B=$PWD/box
boot=''' + BOOT + r'''
ticket=run/boot-incomplete state=run/immich-boot.state
. ./immich343-runtime.sh
. ./immich343-reconnect.sh
stat() {
    if [ "$1" = -c ] && [ "$2" = %u:%a ]; then echo 0:600; else /usr/bin/stat "$@"; fi
}
allowed(){ test ! -e pause; }
ready(){ allowed && test ! -e powerbad && test ! -e missing; }
note_event(){
    echo "$*" >>events
    test ! -e "fail-$1" || exit 95
    if test -e "dip-$1"; then touch powerbad; fi
    if test -e "pause-$1"; then touch pause; fi
}
identify(){
    blue=sda black=sdb
    blue_id=$(instance "$blue")
    black_id=$(instance "$black")
    test ! -e wrong || exit 55
}
edge343(){ note_event "$2" "$3"; }
verify_rules(){ note_event firewall; }
check_services(){ note_event services; }
stop_app(){ note_event stop; }
protect(){ note_event protect "$1"; }
audit_ro(){ note_event audit "$1"; }
catalog(){ note_event catalog; }
close_ro(){ note_event close "$1"; }
activate(){ note_event write "$1"; }
merge_pool(){ note_event pool; cp remounted mountinfo; }
prove_pool(){ note_event prove; }
start_app(){ note_event start; echo 444 >"run/app-$boot.pid"; }
'''

    def write(self, rel, body):
        (self.root / rel).write_text(body + "\n")

    def run_script(self, script, ok=True):
        result = subprocess.run([SHELL, "-s"], input=self.prefix + script + "\n",
                                cwd=self.root, env={"PATH": "/usr/bin:/bin"},
                                text=True, capture_output=True, timeout=8)
        events = (self.root / "events").read_text().splitlines()
        self.assertEqual(result.returncode == 0, ok, result.stderr + result.stdout + repr(events))
        self.assertNotIn("not found", result.stderr)
        self.assertNotIn("No such file", result.stderr)
        return events

    def fault(self, ok=False):
        return self.run_script('''identify
watch_init
mv devices/sdb1 retired
echo replacement >devices/sdb1
if link_intact; then exit 67; fi
recover_pair''', ok)

    def test_idle_watch_reads_only_kernel_metadata(self):
        self.run_script("identify; watch_init; link_intact")
        self.assertFalse((self.root / "events").read_text().strip())
        self.assertFalse((self.root / "run/boot-incomplete").exists())

    def test_second_monitor_cannot_take_the_lock(self):
        with (self.root / "run/immich-reconnect.lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.write("changes", "touch pause")
            self.run_script("identify; watch_online", ok=False)
            self.assertFalse((self.root / "run/immich-reconnect.state").exists())

    def test_real_disk_selection_follows_both_new_numbers_in_reverse_order(self):
        # The contact order is reversed. Follow the enrolled models and geometry.
        self.prefix = self.prefix.replace("identify(){", "unused_identify(){")
        for side, dev, model, size in (("Blue", "sda", "00LPVX-75V0TT0", 976771120),
                                       ("Black", "sdb", "00LPLX-60ZNTT1", 976771087)):
            self.write(f"block/{dev}/device/model", model)
            self.write(f"block/{dev}/size", "976773168")
            self.write(f"block/{dev}/{dev}1/size", str(size))
            self.write(f"private/{side}.pool.sha256", "a" * 64)
            self.write(f"private/{side}.ntfs", "0123456789ABCDEF")
            (self.root / "devices" / dev).touch()
        self.write("remounted", self.mounts.replace("sda1", "sdd1").replace("sdb1", "sdc1")
                   .replace(" 8:1 ", " 8:49 ").replace(" 8:17 ", " 8:33 "))
        events = self.run_script('''identify
watch_init
for mapping in sda:sdd:49 sdb:sdc:33; do
    old=${mapping%%:*}; rest=${mapping#*:}; new=${rest%:*}
    mv "block/$old" "block/$new"
    mv "block/$new/${old}1" "block/$new/${new}1"
    echo "8:${rest#*:}" >"block/$new/${new}1/dev"
    mv "devices/$old" "devices/$new"
    mv "devices/${old}1" "devices/${new}1"
done
if link_intact; then exit 75; fi
recover_pair
link_intact
test "$blue:$black" = sdd:sdc''')
        self.assertIn("start", events)

    def test_hold_is_latched_if_disk_changes_after_audit(self):
        self.prefix += '''catalog(){ note_event catalog; mv devices/sda1 old; touch devices/sda1; }\n'''
        events = self.fault()
        self.assertIn("catalog", events)
        self.assertNotIn("write Blue", events)

    def test_second_proof_failure_keeps_maintenance(self):
        self.prefix += '''prove_pool(){ note_event proof; if test -e proof; then exit 90; fi; touch proof; }\n'''
        events = self.fault()
        self.assertIn("start", events)
        self.assertNotIn("--config /etc/caddy/direct05.Caddyfile", events)

    def test_disabling_monitor_during_checks_prevents_reopening(self):
        self.prefix += '''catalog(){ note_event catalog; mv private/reconnect.sha256 disabled; }\n'''
        events = self.fault()
        self.assertIn("catalog", events)
        self.assertNotIn("write Blue", events)

    def test_detects_reenumeration_with_new_names_or_same_name(self):
        self.run_script('''identify; watch_init
mv block/sda block/sdc
if link_intact; then exit 81; fi
mv block/sdc block/sda
link_intact
mv devices/sda1 old
touch devices/sda1
if link_intact; then exit 82; fi''')

    def test_missing_partition_even_if_the_device_node_survives(self):
        self.run_script('''identify; watch_init
mv block/sdb/sdb1 gone
if link_intact; then exit 81; fi''')

    def test_real_poll_loop_stops_on_operator_pause_and_ignores_a_single_missed_poll(self):
        self.write("changes", """case "$now" in
1010) mv devices/sda1 old;;
1011) mv old devices/sda1;;
*) touch pause;;
esac""")
        self.run_script("identify; watch_online")
        self.assertFalse((self.root / "events").read_text().strip())
        self.assertIn("stopped operator", (self.root / "run/immich-reconnect.state").read_text())

    def test_supervisor_rearms_on_new_pair_and_latches_a_second_failure(self):
        self.write("changes", """if [ "$now" = 1010 ]; then
    mv devices/sdb1 old; touch devices/sdb1
elif test -e run/app-current-""" + BOOT + """ && ! test -e old-two; then
    mv devices/sda1 old-two; touch devices/sda1 fail-audit
fi""")
        events = self.run_script("identify; watch_online", ok=False)
        self.assertEqual(events.count("start"), 1)
        self.assertEqual(events.count("--config /etc/caddy/direct05.Caddyfile"), 1)
        self.assertEqual(events.count("--config /etc/caddy/hold05.Caddyfile"), 2)
        self.assertIn("review audit_ro", (self.root / "run/immich-reconnect.state").read_text())
        self.assertTrue((self.root / "run/boot-incomplete").is_dir())

    def test_new_instances_and_power_loss_reset_the_five_minute_wait(self):
        self.write("changes", """case "$now" in
1100) touch powerbad;;
1150) mv powerbad powergood;;
1350) mv devices/sda1 previous; touch devices/sda1;;
esac""")
        self.fault(ok=True)
        self.assertGreaterEqual(float((self.root / "uptime").read_text().split()[0]), 1650)

    def test_wrong_model_blocks_both_new_disks(self):
        self.write("changes", "touch wrong")
        events = self.fault()
        self.assertIn("stop", events)
        self.assertNotIn("protect Blue", events)

    def test_no_unmount_with_pending_io(self):
        self.write("block/sda/stat", "1 0 0 0 0 0 0 0 7 0 0")
        events = self.fault()
        self.assertIn("stop", events)
        self.assertNotIn("umount upload", events)

    def test_transient_io_drains_before_normal_detach(self):
        self.write("block/sda/stat", "1 0 0 0 0 0 0 0 1 0 0")
        self.write("changes", 'echo "1 0 0 0 1 0 0 0 0 0 0" >block/sda/stat')
        events = self.fault(ok=True)
        self.assertIn("umount upload", events)

    def test_wait_for_power_before_detaching_even_the_healthy_drive(self):
        self.write("powerbad", "")
        self.write("changes", 'if test -f powerbad; then mv powerbad ok; fi')
        events = self.fault(ok=True)
        self.assertIn("umount upload", events)
        self.assertNotIn("unsafe unmount", events)

    def test_post_recovery_hold_never_reuses_stale_pid(self):
        self.prepare_worker("0100000")
        self.write("run/app-current-" + BOOT, "usb-" + BOOT + "-600")
        self.write("run/app-usb-" + BOOT + "-600.pid", "999")
        self.write("proc/321/comm", "other")
        (self.root / "proc/999").mkdir()
        (self.root / "proc/999/root").symlink_to(self.root / "wrong-app")
        self.assertEqual(self.fault(), ["--config /etc/caddy/hold05.Caddyfile"])

    def test_only_expected_nested_backup_bind_detaches(self):
        nested = (f"\n45 44 253:2 /service/data/backup-state {self.root}/root/app/usr/src/app/"
                  "upload/backups/yucca rw shared:8 - f2fs storage rw")
        self.write("mountinfo", self.mounts + nested)
        events = self.fault(ok=True)
        self.assertLess(events.index("umount yucca"), events.index("umount upload"))

    def prepare_worker(self, mode):
        # Keep the real process safety checks. Stub only OS state and signals.
        self.prefix = self.prefix.replace("stop_app(){ note_event stop; }", """
ps(){ echo 'UID PID'; echo '0 1'; if [ ! -f exited ]; then echo '57042 321'; fi; }
signal_fixture(){ echo "signal $1 $2" >>events; touch exited; }""")
        (self.root / "proc/321/fdinfo").mkdir(parents=True)
        (self.root / "proc/net").mkdir()
        (self.root / "proc/321/root").symlink_to(self.root / "root/app")
        self.write("proc/321/status", "Uid: 57042 57042 57042 57042")
        self.write("proc/321/comm", "tini")
        self.write("proc/321/fdinfo/3", f"pos: 0\nflags: {mode}\nmnt_id: 44")
        self.write("proc/net/tcp", "sl local_address")
        self.write("proc/net/tcp6", "sl local_address")

    def test_open_write_blocks_stop(self):
        self.prepare_worker("0100002")
        self.assertEqual(self.fault(), ["--config /etc/caddy/hold05.Caddyfile"])

    def test_pid_reuse_cannot_stop_foreign_process(self):
        self.prepare_worker("0100000")
        self.write("proc/321/status", "Uid: 1000 1000 1000 1000")
        self.assertEqual(self.fault(), ["--config /etc/caddy/hold05.Caddyfile"])

    def test_valid_server_receives_only_one_normal_stop(self):
        self.prepare_worker("0100000")
        events = self.fault(ok=True)
        self.assertEqual([x for x in events if x.startswith("signal")], ["signal -TERM 321"])

    def test_no_stop_if_connections_do_not_drain(self):
        self.prepare_worker("0100000")
        self.write("proc/net/tcp", "0: 0100007F:2FFB 0100007F:AABB 01")
        self.assertEqual(self.fault(), ["--config /etc/caddy/hold05.Caddyfile"])

    def test_reconnect_waits_before_mount_and_opens_only_after_second_proof(self):
        events = self.fault(ok=True)
        self.assertEqual(events[0], "--config /etc/caddy/hold05.Caddyfile")
        self.assertLess(events.index("stop"), events.index("umount upload"))
        self.assertLess(events.index("umount Pool"), events.index("umount Blue"))
        self.assertLess(events.index("protect Black"), events.index("audit Blue"))
        self.assertLess(events.index("audit Black"), events.index("catalog"))
        self.assertLess(events.index("catalog"), events.index("write Blue"))
        self.assertEqual(events[-4:], ["prove", "start", "prove", "--config /etc/caddy/direct05.Caddyfile"])
        self.assertGreaterEqual(float((self.root / "uptime").read_text().split()[0]), 1300)
        self.assertFalse((self.root / "run/boot-incomplete").exists())

    def test_changed_mount_is_never_unmounted(self):
        events = self.run_script('''identify; watch_init
sed 's/^42 /97 /' mountinfo >new; mv new mountinfo
recover_pair''', ok=False)
        self.assertFalse(any(x.startswith("umount") for x in events))

    def test_failed_check_never_opens_routes(self):
        for boundary in ("stop", "protect", "audit", "services", "catalog", "close", "write", "prove", "start"):
            with self.subTest(boundary=boundary):
                self.write("fail-" + boundary, "")
                try:
                    events = self.fault()
                    self.assertIn(boundary, [s.split()[0] for s in events])
                    self.assertFalse(any("direct05" in e for e in events))
                    self.assertTrue((self.root / "run/boot-incomplete").is_dir())
                    if boundary not in ("write", "prove", "start"):
                        self.assertNotIn("write Blue", events)
                finally:
                    self.doCleanups()
                    self.setUp()

    def test_unmount_error_leaves_durable_hold(self):
        self.write("busy", "")
        events = self.fault()
        self.assertNotIn("protect Blue", events)
        self.assertTrue((self.root / "run/boot-incomplete").is_dir())
        self.run_script("identify; watch_init", ok=False)

    def test_new_drop_or_operator_hold_during_inspection_forbids_writes(self):
        for change in ("dip-catalog", "pause-catalog"):
            with self.subTest(change=change):
                self.write(change, "")
                try:
                    events = self.fault()
                    self.assertIn("catalog", events)
                    self.assertNotIn("write Blue", events)
                finally:
                    self.doCleanups()
                    self.setUp()

    def test_prior_review_hold_never_touches_new_disks(self):
        self.write("run/boot-incomplete", "operator")
        self.run_script("identify; watch_init", ok=False)
        self.assertFalse((self.root / "events").read_text().strip())

    def test_unapproved_proxy_configuration_never_arms(self):
        self.write("root/edge/etc/caddy/hold05.Caddyfile", "changed")
        self.run_script("identify; watch_init", ok=False)
        self.assertFalse((self.root / "events").read_text().strip())
