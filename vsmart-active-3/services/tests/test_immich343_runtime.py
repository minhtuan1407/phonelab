"""Exercise disk and local service barriers on RAM fixtures. No host mounts."""
from pathlib import Path
import hashlib
import os
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / "native/immich343-runtime.sh"


class Runtime(unittest.TestCase):
    def setUp(self):
        self.assertTrue(SCRIPT.is_file(), "missing guarded private start")
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.d = d = Path(tmp.name)
        for name in ("private", "run", "logs", "devices", "root/queue/data/appendonlydir",
                     "root/db/var/lib/postgresql/data", "root/queue/work"):
            (d / name).mkdir(parents=True)
        self.queue = q = d / "root/queue/data/appendonlydir"
        self.manifest = q / "appendonly.aof.manifest"
        self.manifest.write_text("file appendonly.aof.1.base.rdb seq 1 type b\n"
                                 "file appendonly.aof.1.incr.aof seq 1 type i\n")
        # Empty VALKEY080 snapshot with EOF and CRC64, then SELECT 0.
        self.base = q / "appendonly.aof.1.base.rdb"
        self.base.write_bytes(bytes.fromhex("56414c4b4559303830ff439da48fc1806c23"))
        self.incr = q / "appendonly.aof.1.incr.aof"
        self.incr.write_bytes(b"*2\r\n$6\r\nSELECT\r\n$1\r\n0\r\n")
        (d / "bin").mkdir()
        (d / "bin/immich343-check.py").write_bytes(SCRIPT.with_name("immich343-check.py").read_bytes())
        (d / "root/queue/work/photos.conf").write_text("bind 127.0.0.1\nport 16384\nappendonly yes\n")
        (d / "mounts").touch()
        (d / "events").touch()
        for name, model, length, parent in [
            ("Blue", "00LPVX-75V0TT0", 976771120, "sda"),
            ("Black", "00LPLX-60ZNTT1", 976771087, "sdb"),
        ]:
            block = d / "block" / parent
            (block / "device").mkdir(parents=True)
            (block / (parent + "1")).mkdir()
            (block / "device/model").write_text(model + "  \n")
            (block / "device/state").write_text("running\n")
            (block / "device/ioerr_cnt").write_text("0x0\n")
            (block / "size").write_text("976773168\n")
            (block / (parent + "1") / "size").write_text(f"{length}\n")
            (block / (parent + "1") / "dev").write_text("8:1\n" if parent == "sda" else "8:17\n")
            (d / "devices" / parent).touch()
            (d / "devices" / (parent + "1")).touch()
            branch = d / "data" / name / "Immich"
            for directory in ("upload", "library", "thumbs", "encoded-video", "profile", "backups"):
                (branch / directory).mkdir(parents=True)
                (branch / directory / ".immich").write_bytes(b"id")
            (branch / f".pool-{name.lower()}.id").write_bytes(name.encode())
            (d / f"private/{name}.pool.sha256").write_text(hashlib.sha256(name.encode()).hexdigest() + "\n")
            (d / f"private/{name}.ntfs").write_text("ABCD01234567EF89\n")
        src = SCRIPT.read_text()
        # Translate only OS paths and the special-device predicate. All commands
        # that can mount, touch a block device or start a process are stubs.
        for old, new in [("/sys/block", str(d / "block")), ("/dev/block", str(d / "devices")),
                         ("/native/bin/immich343-check.py", str(d / "bin/immich343-check.py")),
                         ("/proc/mounts", str(d / "mounts")), ("/proc/1/mountinfo", str(d / "mountinfo")),
                         ("-b \"$part\"", "-f \"$part\""), ("-b \"$whole\"", "-f \"$whole\"")]:
            src = src.replace(old, new)
        (d / "mountinfo").touch()
        (d / "runtime").write_text(src)
        (d / "box").write_text(r'''#!/bin/sh
case "$1" in
 blockdev)
    echo "$2 ${3##*/}" >>events
    case "$2" in
        --setro) echo 1 >"$3.ro";;
        --setrw) echo 0 >"$3.ro";;
        --getro) cat "$3.ro";;
        *) exit 99;;
    esac;;
 umount) echo "unmount ${2##*/}" >>events
    awk -v m="$2" '$2!=m' mounts >tmp && mv tmp mounts;;
 sleep) exit 0;;
 awk|stat|grep|basename|readlink|sha256sum|cat|ls|tr|cut) exec "$@";;
 *) echo "forbidden $1" >&2; exit 99;;
esac
''')
        (d / "box").chmod(0o700)
        self.prefix = r'''
set -eu
R=$PWD
A=$R
V=$R
D=$R
B=$R/box
boot=abc
. ./runtime
ready() { test ! -e power-failed; }
admin() {
    echo "admin $1 ${2:-}" >>events
    case "$1" in
    /usr/bin/python3)
        if test "$3" = -c || test "$4" = queue; then "$@"; else test ! -e bad-serial; fi;;
    /usr/bin/ntfsinfo) if test -e dirty;then echo 'Volume Flags: 0x0001'
        else echo 'Volume Flags: 0x0000';fi;;
    /usr/bin/ntfsfix) test "$2" = --no-action; echo 'Mounting volume... OK';;
    /usr/sbin/ntfsresize)
        test "$2" = --info || exit 98
        echo 'Accounting clusters ...'
        if test -e mismatch;then echo 'Cluster accounting failed';fi
        if test -e err;then echo 0x1 >block/sda/device/ioerr_cnt;fi
        echo 'Space in use : 1 MB';;
    /usr/bin/ntfs-3g.probe) test "$2" = --readonly;;
    /bin/ntfs-3g)
        case "$5" in ro,norecover,*|ro,*,norecover,*) mode=ro;; rw,norecover,*) mode=rw;; *) exit 97;; esac
        echo "mount $mode ${3##*/}" >>events
        echo "$2 $3 fuseblk $mode,noatime 0 0" >>mounts;;
    *) exit 96;;
    esac
}
pg343() {
    echo "$1" >>events
    case "$1" in
    pg_controldata) echo "Database cluster state:   ${dbstate:-in production}";;
    pg_ctl) test "${pgfail:-no}" != yes;;
    psql) echo livephoto;;
    *) exit 95;;
    esac
}
guest343() {
    echo "$2" >>events
    case "$2" in
    */valkey-check-rdb|*/valkey-check-aof)
        test "$#" = 3 && test "$1" = queue || exit 95
        case "$3" in /data/appendonlydir/appendonly.aof.*) ;; *) exit 95;; esac
        if test -n "${VALKEY_QEMU_ROOT:-}"; then
            qemu-aarch64-static -L "$VALKEY_QEMU_ROOT" "$VALKEY_QEMU_ROOT$2" "root/queue$3"
        else
            case "$2:$3" in
                */valkey-check-rdb:*.base.rdb)
                    cmp -s "root/queue$3" good.rdb || exit 91
                    echo '[offset 18] Checksum OK';;
                */valkey-check-aof:*.incr.aof)
                    test ! -s "root/queue$3" || cmp -s "root/queue$3" good.aof || exit 92;;
                *) exit 93;;
            esac
        fi;;
    */valkey-server) case "$*" in *"--aof-load-truncated no"*) true;; *) exit 94;; esac;;
    /bin/sh) echo PONG;;
    *) exit 93;;
    esac
}
'''
        (d / "good.rdb").write_bytes(self.base.read_bytes())
        (d / "good.aof").write_bytes(self.incr.read_bytes())

    def call(self, cmd, ok=True):
        run = subprocess.run(["/bin/sh", "-s"], cwd=self.d, input=self.prefix + "\n" + cmd,
                             text=True, capture_output=True, timeout=4,
                             env=dict(os.environ, PATH="/bin:/usr/bin"))
        events = (self.d / "events").read_text()
        self.assertEqual(run.returncode == 0, ok, run.stderr + run.stdout + events)
        return events

    def test_first_migration_has_a_separate_bounded_readiness_window(self):
        self.call('test "$(app_attempts)" = 75')
        self.call('test "$(app_attempts recovery)" = 75')
        self.call('test "$(app_attempts migration)" = 300')
        runtime = SCRIPT.read_text()
        preflight = runtime.split("preflight() {", 1)[1].split("identify() {", 1)[0]
        self.assertIn("verify_app_build", preflight)
        launch = runtime.split("start_app() {", 1)[1].split("publish() {", 1)[0]
        self.assertIn('limit=$(app_attempts "${1:-}")', launch)
        self.assertIn('test "$i" -lt "$limit" || exit 83', launch)
        for part in ("Microservices:NestApplication", "Api:NestApplication", "/api/server/ping", "/api/users/me"):
            self.assertIn(part, launch)

    def test_release_requires_the_reviewed_metadata_module(self):
        module = self.d / "root/app/usr/src/app/server/dist/services/metadata.service.js"
        module.parent.mkdir(parents=True)
        module.write_bytes(b"reviewed")
        pin = self.d / "private/app401.sha256"
        self.call("verify_app_build", ok=False)
        pin.write_text(hashlib.sha256(module.read_bytes()).hexdigest() + "\n")
        package = module.parents[2] / "package.json"
        self.call("verify_app_build", ok=False)
        package.write_text('{"name":"immich","version":"3.4.3"}')
        self.call("verify_app_build", ok=False)
        package.write_text('{"name":"immich","version":"4.0.1"}')
        self.call("verify_app_build")
        pin.write_text("malformed")
        self.call("verify_app_build", ok=False)
        pin.write_text(hashlib.sha256(module.read_bytes()).hexdigest() + "\n")
        module.write_bytes(b"unpatched")
        self.call("verify_app_build", ok=False)
        module.unlink()
        module.symlink_to(self.d / "good.rdb")
        pin.write_text(hashlib.sha256(module.read_bytes()).hexdigest() + "\n")
        self.call("verify_app_build", ok=False)

    def test_direct_play_settings_and_release_guard_apply_to_every_start(self):
        launch = SCRIPT.read_text().split("start_app() {", 1)[1].split("publish() {", 1)[0]
        self.assertLess(launch.index("verify_app_build"), launch.index("setsid"))
        for flag in ("IMMICH_CONFIG_FFMPEG_TRANSCODE=disabled",
                     "IMMICH_CONFIG_FFMPEG_REALTIME_ENABLED=false",
                     "IMMICH_CONFIG_MACHINE_LEARNING_ENABLED=false",
                     "IMMICH_BUILD_IMAGE=v4.0.1"):
            self.assertIn(flag, launch)
        self.assertNotIn("IMMICH_IGNORE_MOUNT_CHECK_ERRORS=true", launch)

    def test_identity_and_readonly_both_before_writable_even_if_letters_swap(self):
        log = self.call("""identify
protect Blue; protect Black
audit_ro Blue; audit_ro Black
close_ro Blue; close_ro Black
activate Blue; activate Black""")
        self.assertLess(log.index("--setro sdb"), log.index("mount ro Blue"))
        self.assertLess(log.index("unmount Black"), log.index("--setrw sda"))
        self.assertIn("mount rw Black", log)
        self.assertIn("mount rw Blue", log)

    def test_unknown_model_or_wrong_geometry_refused_before_writes(self):
        (self.d / "block/sda/device/model").write_text("foreign\n")
        self.call("identify; protect Blue", ok=False)
        self.assertFalse((self.d / "events").read_text())
        (self.d / "block/sda/device/model").write_text("00LPVX-75V0TT0\n")
        (self.d / "block/sda/sda1/size").write_text("976771087\n")
        self.call("identify; protect Blue", ok=False)
        self.assertFalse((self.d / "events").read_text())

    def test_corruption_or_io_error_never_promotes(self):
        for fault in ("dirty", "bad-serial", "mismatch", "err"):
            with self.subTest(fault=fault):
                (self.d / fault).touch()
                events = self.call("identify; protect Blue; audit_ro Blue; activate Blue", ok=False)
                self.assertNotIn("--setrw", events)
                self.assertNotIn("mount rw", events)
                (self.d / fault).unlink()

    def test_swapped_device_after_audit_keeps_write_protection(self):
        log = self.call("""identify; protect Blue; audit_ro Blue; close_ro Blue
mv block/sda block/other
cp -r block/other block/sda
activate Blue""", ok=False)
        self.assertIn("unmount Blue", log)
        self.assertNotIn("--setrw", log)

    def test_wrong_immich_marker_prevents_mount_promotion(self):
        (self.d / "data/Black/Immich/.pool-black.id").write_text("different")
        log = self.call("identify; protect Black; audit_ro Black; close_ro Black; activate Black", ok=False)
        self.assertIn("mount ro Black", log)
        self.assertNotIn("--setrw", log)

    def test_damaged_snapshot_or_increment_never_starts_database(self):
        for part in (self.base, self.incr):
            original = part.read_bytes()
            with self.subTest(part=part.name):
                part.write_bytes(original[:-1])
                log = self.call("recover_local", ok=False)
                self.assertNotIn("pg_ctl", log)
                self.assertNotIn("valkey-server", log)
                self.assertEqual(part.read_bytes(), original[:-1])
            part.write_bytes(original)

    def test_queue_checks_all_increments_after_rewrite(self):
        self.base.rename(self.queue / "appendonly.aof.2.base.rdb")
        more = self.queue / "appendonly.aof.9.incr.aof"
        more.touch()
        self.manifest.write_text("file appendonly.aof.2.base.rdb seq 2 type b\n"
                                 "file appendonly.aof.1.base.rdb seq 1 type h\n"
                                 "file appendonly.aof.1.incr.aof seq 1 type i\n"
                                 "file appendonly.aof.9.incr.aof seq 9 type i\n")
        self.assertIn("pg_ctl", self.call("recover_local"))
        (self.d / "events").write_text("")
        more.write_bytes(b"*2\r\n$6\r\nSELECT\r\n")
        self.assertNotIn("pg_ctl", self.call("recover_local", ok=False))

    def test_queue_requires_a_complete_ordered_manifest_and_regular_parts(self):
        base, incr = self.manifest.read_text().splitlines(keepends=True)
        for text in [base, incr, incr + base, base + incr + incr, base + base + incr,
                     base + incr.rstrip(), base + incr.replace("seq 1", "seq 3"),
                     base + incr.replace("file ", "file ../"), base + incr + "unknown\n",
                     base + incr + "file appendonly.aof.8.incr.aof seq 8 type i\n"]:
            with self.subTest(text=text):
                (self.d / "events").write_text("")
                self.manifest.write_text(text)
                self.assertNotIn("pg_ctl", self.call("recover_local", ok=False))
        self.manifest.write_text(base + incr)
        self.incr.unlink()
        self.incr.symlink_to(self.d / "good.aof")
        self.assertNotIn("pg_ctl", self.call("recover_local", ok=False))

    def test_unlisted_increment_cannot_be_silently_dropped(self):
        (self.queue / "appendonly.aof.2.incr.aof").write_bytes(self.incr.read_bytes())
        self.assertNotIn("pg_ctl", self.call("recover_local", ok=False))

    def test_bytes_after_snapshot_checksum_block_start(self):
        self.base.write_bytes(self.base.read_bytes() + b"unexpected")
        self.assertNotIn("pg_ctl", self.call("recover_local", ok=False))

    def test_proxy_grants_only_the_oci_peer_on_wireguard(self):
        log = self.call(r'''
iptables() {
    case "$3" in
        -C) if test "$2" = 4; then return 0; fi
            shift 3
            grep -Fxq -- "$*" events ;;
        -A|-I) shift 3; echo "$*" >>events;;
        *) exit 92;;
    esac
}
ip6tables() { iptables "$@"; }
install_rules
install_rules
''')
        rules = [line for line in log.splitlines() if line.startswith("VSMART_ALGO ")]
        self.assertEqual(rules, [
            f"VSMART_ALGO -s 10.77.0.1/32 -d 10.77.0.12/32 -i tun+ -p tcp --dport {p} -j RETURN"
            for p in (2283, 2284)])
        self.assertNotIn("18443", log)
        self.assertIn("--dport 12283 -m owner --uid-owner 57043 -j ACCEPT", log)
        self.assertIn("--dport 12283 -m owner ! --uid-owner 0 -j REJECT", log)

    def test_firewall_query_error_does_not_install_a_grant(self):
        self.call(r'''
iptables() {
    case "$3" in
        -C) if test "$2" = 4; then return 0; fi; return 2;;
        *) echo "$*" >>events;;
    esac
}
ip6tables() { iptables "$@"; }
install_rules
''', ok=False)
        self.assertEqual((self.d / "events").read_text(), "")

    def test_crash_recovery_uses_native_postgres_and_nontruncating_queue(self):
        original = {p.name: p.read_bytes() for p in self.queue.iterdir()}
        log = self.call("recover_local")
        self.assertEqual(original, {p.name: p.read_bytes() for p in self.queue.iterdir()})
        self.assertIn("pg_controldata", log)
        self.assertIn("pg_ctl", log)
        self.assertIn("valkey-check-aof", log)
        self.assertIn("valkey-server", log)

    def test_database_or_queue_cannot_be_recreated_silently(self):
        log = self.call("dbstate=unknown; recover_local", ok=False)
        self.assertNotIn("pg_ctl", log)
        (self.d / "root/queue/data/appendonlydir/appendonly.aof.manifest").unlink()
        log = self.call("recover_local", ok=False)
        self.assertNotIn("valkey-server", log)
