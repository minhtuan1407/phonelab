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
  blockdev)
    case "$2" in
      --setro) echo "protect ${3##*/}" >>events; touch "ro-${3##*/}";;
      --getro) if [ -f "ro-${3##*/}" ]; then echo 1; else echo 0; fi;;
      *) exit 6;;
    esac;;
  umount)
    test ! -e powerbad || echo "unsafe unmount" >>events
    echo "umount ${2##*/}" >>events
    test ! -f busy || exit 5
    awk -v t="$2" '$5!=t' mountinfo >new && mv new mountinfo
    if [ -f disappeared ] && [ "${2##*/}" = yucca ]; then exit 1; fi;;
  *) echo "Unexpected applet $1" >&2; exit 99;;
esac''')
        (d / "box").chmod(0o700)
        # Rewrite external interfaces. Keep the real instance() fingerprint.
        for file in ("immich343-runtime.sh", "immich343-reconnect.sh"):
            if not (NATIVE / file).exists():
                continue
            source = (NATIVE / file).read_text()
            for old, new in (("/sys/kernel/debug/bdi", "bdi"), ("/sys/block", "block"), ("/dev/block", "devices"),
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

    def pending(self, disk="sdb", reads=4, writes=0):
        self.write(f"block/{disk}/inflight", f"{reads} {writes}")
        self.write(f"block/{disk}/stat", f"10 0 800 3 7 0 400 1 {reads + writes} 100 200")
        self.write(f"block/{disk}/device/iodone_cnt", "0xa1")

    def test_only_static_black_reads_qualify_after_three_continuous_minutes(self):
        self.pending()
        self.run_script('''identify; watch_init
for now in $(seq 1000 10 1170); do observe_io; test -z "$stall"; done
observe_io
test -z "$stall"
now=1180; observe_io; test "$stall" = black-read
echo "0 0" >block/sdb/inflight
echo "14 0 900 3 7 0 400 1 0 100 200" >block/sdb/stat
now=1190; observe_io; test -z "$stall"''')

    def test_progress_and_missed_samples_reset_the_clock(self):
        self.pending()
        self.run_script('''identify; watch_init
for now in $(seq 1000 10 1160); do observe_io; test -z "$stall"; done
echo 0xa2 >block/sdb/device/iodone_cnt
for now in $(seq 1170 10 1330); do observe_io; test -z "$stall"; done
for now in $(seq 1410 10 1570); do observe_io; test -z "$stall"; done
echo "11 0 804 3 7 0 400 1 4 100 200" >block/sdb/stat
for now in $(seq 1580 10 1740); do observe_io; test -z "$stall"; done''')

    def test_stalled_writes_never_permit_a_reset(self):
        self.pending(writes=1)
        self.run_script('''identify; watch_init
for now in $(seq 1000 10 1200); do observe_io; done
test "$stall" = unsafe''')

    def test_blue_or_both_stalled_only_enter_maintenance(self):
        self.pending("sda")
        self.run_script('''identify; watch_init
for now in $(seq 1000 10 1200); do observe_io; done
test "$stall" = unsafe''')
        self.pending()
        events = self.run_script("identify; watch_online", ok=False)
        self.assertEqual(events, ["--config /etc/caddy/hold05.Caddyfile"])
        self.assertIn("review stalled-io", (self.root / "run/immich-reconnect.state").read_text())
        self.assertTrue((self.root / "run/boot-incomplete").is_dir())

    def test_missing_permission_closes_access_without_a_port_command(self):
        self.pending()
        events = self.run_script("identify; watch_online", ok=False)
        self.assertEqual(events, ["--config /etc/caddy/hold05.Caddyfile"])
        self.assertIn("review stalled-io", (self.root / "run/immich-reconnect.state").read_text())

    def test_active_other_disk_forbids_interruption(self):
        self.pending()
        self.run_script('''identify; watch_init
for now in $(seq 1000 10 1170); do observe_io; done
echo "1 0 2 0 5 0 7 0 1 0 0" >block/sda/stat
echo "0 1" >block/sda/inflight
echo 0x8 >block/sda/device/iodone_cnt
now=1180; observe_io; test "$stall" = unsafe''')

    def arm_black(self):
        self.prepare_worker("0100000")
        self.pending()
        self.write("private/black-read-recovery", "2-4.1 1234:5678 9999:1234 2 3")
        self.write("proc/mounts", "")
        for side, dev, model, size, number in (("Blue", "sda", "00LPVX-75V0TT0", 976771120, "8:0"),
                                               ("Black", "sdb", "00LPLX-60ZNTT1", 976771087, "8:16")):
            self.write(f"block/{dev}/device/model", model)
            self.write(f"block/{dev}/size", "976773168")
            self.write(f"block/{dev}/dev", number)
            self.write(f"block/{dev}/{dev}1/size", str(size))
            self.write(f"private/{side}.pool.sha256", "a" * 64)
            self.write(f"private/{side}.ntfs", "0123456789ABCDEF")
            (self.root / "devices" / dev).touch()
        for dev in ("8:0", "8:1-fuseblk", "8:16", "8:17-fuseblk", "0:38"):
            (self.root / "bdi" / dev).mkdir(parents=True)
            self.write(f"bdi/{dev}/stats", "BdiWriteback: 0 kB\nBdiReclaimable: 0 kB")
        self.write("remounted", self.mounts.replace("sdb1", "sdd1").replace(" 8:17 ", " 8:49 "))
        self.prefix = self.prefix.replace("identify(){", "unused_identify(){").replace(
            "protect(){ note_event", "unused_protect(){ note_event")
        self.prefix += r'''
admin(){
    test "$1 $2 $3" = "/usr/bin/python3 -IB /native/bin/immich343-stall.py"
    test "$5 $6 $7 $8" = "sda sdb 321 10:800:7:400:4:4:0:0xa1"
    test -f exited
    note_event "$4"
    if [ "$4" = interrupt ]; then
        test -f ro-sda1 && test -f ro-sda
        test ! -f ro-sdb1
        test ! -f run/boot-incomplete/black-once
        touch run/boot-incomplete/black-once
        if [ -f no-rejoin ]; then return 0; fi
        mv block/sdb block/sdd
        mv block/sdd/sdb1 block/sdd/sdd1
        echo "8:49" >block/sdd/sdd1/dev
        echo "8:48" >block/sdd/dev
        mv devices/sdb1 devices/sdd1
        mv devices/sdb devices/sdd
        echo "0 0" >block/sdd/inflight
        echo "0 0 0 0 0 0 0 0 0 0 0" >block/sdd/stat
        if [ -f peer-lost ]; then mv devices/sda1 replaced; touch devices/sda1; fi
    else
        test "$4" = check
        if [ -f progress ]; then echo 0xa2 >block/sdb/device/iodone_cnt; fi
    fi
}
'''
        self.write("changes", f"if [ -f run/app-current-{BOOT} ]; then touch pause; fi")

    def test_watch_stall_isolates_blue_and_reopens_only_after_both_proofs(self):
        self.arm_black()
        events = self.run_script("identify; watch_online")
        self.assertEqual(events[:6], ["--config /etc/caddy/hold05.Caddyfile", "signal -TERM 321",
                                      "check", "umount Blue", "protect sda1", "protect sda"])
        self.assertEqual(events.count("interrupt"), 1)
        self.assertEqual(events.count("umount Blue"), 1)
        self.assertLess(events.index("interrupt"), events.index("protect sdd1"))
        self.assertLess(events.index("protect sdd"), events.index("umount Black"))
        self.assertLess(events.index("audit Black"), events.index("catalog"))
        self.assertLess(events.index("catalog"), events.index("write Blue"))
        self.assertEqual(events[-4:], ["prove", "start", "prove", "--config /etc/caddy/direct05.Caddyfile"])
        self.assertFalse((self.root / "run/boot-incomplete").exists())
        self.assertGreaterEqual(float((self.root / "uptime").read_text().split()[0]), 1490)

    def test_no_second_try_after_failed_request_missing_disk_or_peer_loss(self):
        for reason in ("no-rejoin", "peer-lost", "fail-interrupt", "fail-audit", "fail-catalog"):
            with self.subTest(reason=reason):
                self.arm_black()
                self.write(reason, "")
                try:
                    events = self.run_script("identify; watch_online", ok=False)
                    self.assertEqual(events.count("interrupt"), 1)
                    self.assertNotIn("write Blue", events)
                    self.assertNotIn("start", events)
                    self.assertTrue((self.root / "run/boot-incomplete").exists())
                finally:
                    self.doCleanups()
                    self.setUp()

    def test_abort_before_interrupt_on_changes_or_unsafe_detach(self):
        for reason in ("busy", "progress", "fail-check", "dip-check", "pause-check", "powerbad"):
            with self.subTest(reason=reason):
                self.arm_black()
                self.write(reason, "")
                try:
                    events = self.run_script("identify; watch_online", ok=False)
                    if reason != "powerbad":
                        self.assertIn("check", events)
                    self.assertNotIn("interrupt", events)
                    self.assertNotIn("unsafe unmount", events)
                finally:
                    self.doCleanups()
                    self.setUp()

    def test_writeback_dirty_pages_or_incomplete_stats_block_interruption(self):
        for name, stats in (("8:1-fuseblk", "BdiWriteback: 0 kB\nBdiReclaimable: 4 kB"),
                            ("8:16", "BdiWriteback: 4 kB\nBdiReclaimable: 0 kB"),
                            ("0:38", "BdiWriteback: 0 kB"),
                            ("8:17-fuseblk", "BdiWriteback: 0 kB\nBdiWriteback: 0 kB")):
            with self.subTest(name=name):
                self.arm_black()
                self.write(f"bdi/{name}/stats", stats)
                try:
                    events = self.run_script("identify; watch_online", ok=False)
                    self.assertNotIn("umount Blue", events)
                    self.assertNotIn("interrupt", events)
                finally:
                    self.doCleanups()
                    self.setUp()

    def test_changed_permission_or_open_writable_file_forbids_action(self):
        self.arm_black()
        self.write("changes", 'echo "other" >private/black-read-recovery')
        events = self.run_script("identify; watch_online", ok=False)
        self.assertEqual(events, ["--config /etc/caddy/hold05.Caddyfile"])

    def test_stall_never_signals_writer(self):
        self.arm_black()
        self.write("proc/321/fdinfo/3", "pos: 0\nflags: 0100002\nmnt_id: 44")
        events = self.run_script("identify; watch_online", ok=False)
        self.assertEqual(events, ["--config /etc/caddy/hold05.Caddyfile"])

    def test_old_empty_connections_may_drain_on_term(self):
        self.arm_black()
        self.write("proc/net/tcp", "0: 0100007F:2FFB 0100007F:AABB 01 00000000:00000000 0 0 57042 0 126")
        self.write("changes", (self.root / "changes").read_text() +
                   'if [ -f exited ]; then echo header >proc/net/tcp; fi')
        events = self.run_script("identify; watch_online")
        self.assertEqual(events.count("interrupt"), 1)
        self.assertGreaterEqual(float((self.root / "uptime").read_text().split()[0]), 1520)

    def test_client_with_data_blocks_even_a_confirmed_stall(self):
        self.arm_black()
        self.write("proc/net/tcp", "0: 0100007F:2FFB 0100007F:AABB 01 00000000:00000002 0 0 57042 0 126")
        events = self.run_script("identify; watch_online", ok=False)
        self.assertEqual(events, ["--config /etc/caddy/hold05.Caddyfile"])

    def test_disappearing_nested_bind_is_allowed_only_if_gone(self):
        self.arm_black()
        self.write("disappeared", "")
        nested = (f"\n45 44 253:2 /service/data/backup-state {self.root}/root/app/usr/src/app/"
                  "upload/backups/yucca rw shared:8 - f2fs storage rw")
        self.write("mountinfo", self.mounts + nested)
        events = self.run_script("identify; watch_online")
        self.assertIn("umount yucca", events)
        self.assertIn("start", events)

    def missing_https(self, extra=""):
        (self.root / "proc/net").mkdir(parents=True)
        sockets = ["sl local_address"]
        for port, uid in (("08EB", 57043), ("08EC", 57043), ("9971", 57043), ("2FFB", 57042)):
            sockets.append(f"0: 0100007F:{port} 00000000:0000 0A 00000000:00000000 0 0 {uid}")
        self.write("proc/net/tcp", "\n".join(sockets) + "\n" + extra)
        self.write("proc/net/tcp6", "sl local_address")
        self.write("changes", 'if [ "$now" -gt 1200 ]; then touch pause; fi')
        self.prefix += r'''
edge343(){
    if [ "$1" = adapt ]; then echo "{}"; return; fi
    note_event "$@"
    if [ ! -f still-missing ]; then
        echo "1: 0100007F:01BB 00000000:0000 0A 00000000:00000000 0 0 57043" >>proc/net/tcp
    fi
}
admin(){
    test "$*" = "/usr/bin/python3 -IB /native/bin/immich343-stall.py live-profile" || exit 92
    read -r data
    test "$data" = "{}" && test ! -f maintenance
}
'''

    def test_persistent_lost_listener_reloads_pinned_live_profile_without_stopping_app(self):
        self.missing_https()
        events = self.run_script("identify; watch_online")
        self.assertEqual(events, ["firewall", "reload --force --config /etc/caddy/direct05.Caddyfile --adapter caddyfile"])
        self.assertFalse((self.root / "run/boot-incomplete").exists())

    def test_no_reload_on_a_single_missed_listener(self):
        self.missing_https()
        self.write("changes", '''if [ "$now" = 1050 ]; then
    echo "1: 0100007F:01BB 00000000:0000 0A 00000000:00000000 0 0 57043" >>proc/net/tcp
elif [ "$now" -gt 1200 ]; then touch pause; fi''')
        self.assertFalse(self.run_script("identify; watch_online"))

    def test_no_listener_reload_over_maintenance_or_clients(self):
        for extra in ("0: 0100007F:2FFB 0100007F:AABB 01 00000000:00000000 0 0 57042 0 126",
                      "1: 0100007F:01BB 00000000:0000 0A 00000000:00000000 0 0 99", ""):
            with self.subTest(extra=extra):
                self.missing_https(extra)
                if not extra:
                    self.write("maintenance", "")
                try:
                    events = self.run_script("identify; watch_online")
                    self.assertFalse(any("reload" in e for e in events))
                finally:
                    self.doCleanups()
                    self.setUp()

    def test_failed_listener_reload_cannot_loop_or_prevent_storage_monitoring(self):
        self.missing_https()
        self.write("still-missing", "")
        self.write("changes", '''if [ "$now" = 1140 ]; then
    mv devices/sdb1 old; touch devices/sdb1 fail-stop
fi''')
        events = self.run_script("identify; watch_online", ok=False)
        self.assertEqual(sum("--force" in e for e in events), 1)
        self.assertTrue((self.root / "run/boot-incomplete").exists())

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
