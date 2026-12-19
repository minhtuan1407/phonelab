"""Run the phone's real boot policy with a virtual uptime clock and PPM writes."""
from pathlib import Path
import os
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
BOOT = "01111111-2222-4333-8444-556677889901"


class BootPower(unittest.TestCase):
    def setUp(self):
        t = tempfile.TemporaryDirectory()
        self.addCleanup(t.cleanup)
        self.d = Path(t.name)
        for path in ("run", "bin", "logs", "ppm", "battery", "hooks"):
            (self.d / path).mkdir()
        for path, val in {
            "boot": BOOT, "uptime": "80.50 0.0", "device": "coconut",
            "completed": 1, "starts": 1, "vbus": 5010, "role": "sink",
            "battery/voltage_now": 4165000, "battery/temp": 335,
            "battery/status": "Charging", "ppm/dlpt_limit": "PPM DLPT activate = 1",
            "events": "", "scenario": "", "tick": 0
        }.items():
            self.put(path, val)
        self.env = dict(os.environ, PATH=str(self.d / "bin") + ":" + os.environ["PATH"])
        self.exe("getprop", """case "$1" in
ro.product.device) cat device ;;
sys.boot_completed) cat completed ;;
sys.system_server.start_count) cat starts ;;
ro.adb.secure) echo 1 ;;
service.adb.tcp.port) echo 5555 ;;
*) exit 5 ;;
esac""")
        self.exe("sleep", """read now rest <uptime
n=$((${now%.*}+$1))
[ "$n" -le 1800 ] || exit 99
echo "$n.0 0.0" >uptime
. ./scenario""")
        self.exe("ppm-write", """read now rest <uptime
echo "${now%.*} $1 $2" >>events
if [ -f fail ] && [ "$2" = "$(cat fail)" ]; then exit 1; fi
set -- "$1" $2
case "$1" in
 ut_fix_core_num) printf 'cluster 0 fix core num = %s\\ncluster 1 fix core num = %s\\n' "$2" "$3" >"ppm/$1";;
 hard_userlimit_max_cpu_freq)
  case "$3" in
   793000) idx=15 ;; 1014000) idx=13 ;; 1326000) idx=10 ;;
   1677000) idx=5 ;; -1) idx=-1 ;; *) exit 3 ;;
  esac
  echo "$2: min_freq_idx = -1, max_freq_idx = $idx" >"ppm/f$2"
  cat ppm/f* >"ppm/$1" ;;
 *) exit 2 ;;
esac""")
        # Magisk BusyBox ships flock. Debian's build omits the applet.
        self.exe("toolbox", 'exec "$@"')
        self.copy("native/boot-power.sh", "bin/boot-power.sh")

    def copy(self, path, dst):
        src = (ROOT / path).read_text()
        for key, val in {
            "/data/vsmart-native": str(self.d), "/data/adb/service.d": str(self.d / "hooks"),
            "/system/bin/sh": os.environ.get("TEST_ANDROID_SHELL", "/bin/sh"), "/data/adb/magisk/busybox": str(self.d / "bin/toolbox"),
            "/proc/ppm/policy": str(self.d / "ppm"), "/proc/uptime": str(self.d / "uptime"),
            "/proc/sys/kernel/random/boot_id": str(self.d / "boot"),
            "/proc/sys/net/ipv4/ip_unprivileged_port_start": str(self.d / "port"),
            "/data/adb/vsmart-server": str(self.d / "guard"),
            "/sys/block": str(self.d / "block"), "/proc/mounts": str(self.d / "mounts"),
            "/sys/class/net/wlan0/operstate": str(self.d / "wifi-link"),
            "/system/bin/settings": str(self.d / "bin/settings"),
            "/system/bin/ip": str(self.d / "bin/ip"),
            "/system/bin/svc": str(self.d / "bin/svc"),
            "/sys/class/dual_role_usb/dual-role-type_c_port0/data_role": str(self.d / "data_role"),
            "/sys/class/power_supply/battery": str(self.d / "battery"),
            "/sys/devices/platform/charger/ADC_Charger_Voltage": str(self.d / "vbus"),
            "/sys/class/dual_role_usb/dual-role-type_c_port0/power_role": str(self.d / "role"),
            'echo "$2" > "$ppm/$1"': 'ppm-write "$1" "$2"',
        }.items():
            src = src.replace(key, val)
        # BusyBox ash may implement sleep as a builtin. Force the virtual clock.
        src = src.replace("sleep ", str(self.d / "bin/sleep") + " ")
        self.put(dst, src)
        (self.d / dst).chmod(0o700)

    def put(self, path, data):
        (self.d / path).write_text(str(data) + "\n")

    def exe(self, name, body):
        self.put("bin/" + name, "#!/bin/sh\n" + body)
        (self.d / "bin" / name).chmod(0o700)

    def run_script(self, *args, ok=True):
        result = subprocess.run(["busybox", "sh", *args], cwd=self.d, env=self.env,
                                timeout=12, text=True, capture_output=True)
        self.assertEqual(result.returncode == 0, ok, result.stderr + result.stdout)
        return result

    def gate(self, *args, ok=True):
        return self.run_script("bin/boot-power.sh", *args, ok=ok)

    def events(self, suffix=""):
        data = (self.d / "events").read_text().splitlines()
        return [e for e in data if e and e.endswith(suffix)]

    def released(self):
        return int(self.events("ut_fix_core_num -1 -1")[0].split()[0])

    def test_five_minutes_then_1326_ceiling_once_on_both_clusters(self):
        self.gate("wait")
        self.assertIn("ut_fix_core_num 2 0", self.events()[2])
        self.assertGreaterEqual(self.released(), 380)
        self.assertLess(self.released(), 430)
        for cluster in (0, 1):
            values = [int(e.split()[-1]) for e in self.events()
                      if f"hard_userlimit_max_cpu_freq {cluster} " in e]
            self.assertEqual(values, [793000, 1014000, 1326000])
        self.gate("wait")
        self.assertEqual(len(self.events("ut_fix_core_num -1 -1")), 1)
        self.gate("ready")
        self.gate("is-ready")

    def test_changed_ppm_cannot_reuse_previous_ready_flag(self):
        self.gate("wait")
        self.gate("ready")
        self.put("ppm/hard_userlimit_max_cpu_freq",
                 "0: min_freq_idx = -1, max_freq_idx = 10\n"
                 "1: min_freq_idx = -1, max_freq_idx = -1")
        self.gate("is-ready", ok=False)
        self.gate("ready", ok=False)
        self.put("events", "")
        self.gate("wait")
        self.assertGreaterEqual(self.released(), 700)
        self.gate("ready")
        self.gate("is-ready")

    def test_wrong_cluster_or_lost_dlpt_blocks_handoff(self):
        self.gate("wait")
        self.put("ppm/dlpt_limit", "PPM DLPT activate = 0")
        self.gate("ready", ok=False)
        self.put("ppm/dlpt_limit", "PPM DLPT activate = 1")
        self.put("ppm/hard_userlimit_max_cpu_freq",
                 "0: min_freq_idx = -1, max_freq_idx = 10\n" * 2)
        self.gate("ready", ok=False)

    def test_incomplete_boot_lowers_retry_load_then_clears(self):
        self.gate("wait")
        self.gate("is-ready", ok=False)
        self.put("boot", "1" + BOOT[1:])
        self.put("events", "")
        self.gate("wait")
        self.assertIn("ut_fix_core_num 1 0", self.events()[2])
        self.gate("ready")
        self.put("boot", "2" + BOOT[1:])
        self.gate("is-ready", ok=False)
        self.put("events", "")
        self.gate("wait")
        self.assertIn("ut_fix_core_num 2 0", self.events()[2])

    def test_state_flush_uses_magisk_sync_for_file_and_directory_only(self):
        self.exe("toolbox", '''if [ "$1" = sync ];then echo "$*" >>flushes; exit 0; fi
exec "$@"''')
        self.gate("mark")
        self.gate("wait")
        self.gate("ready")
        self.gate("wait")
        expected = f"sync {self.d}/run/boot-power.state {self.d}/run"
        self.assertEqual((self.d / "flushes").read_text().splitlines(), [expected] * 3)

    def test_android_restart_and_power_interruption_reset_timer(self):
        self.put("completed", 0)
        self.put("scenario", """[ "$n" -lt 135 ] || echo 1 > completed
[ "$n" -lt 250 ] || echo 2 > starts
if [ "$n" -ge 365 ] && [ "$n" -lt 405 ];then echo 4280 >vbus;else echo 4980 >vbus;fi""")
        self.gate("wait")
        self.assertGreaterEqual(self.released(), 705)

    def test_dip_in_ramp_reapplies_low_limits_and_requalifies(self):
        self.put("scenario", """if [ ! -f dipped ] && grep -q 'ut_fix_core_num 4 0' events;then
touch dipped
echo 3500000 >battery/voltage_now
else echo 4165000 >battery/voltage_now;fi""")
        self.gate("wait")
        self.assertGreaterEqual(len(self.events("ut_fix_core_num 2 0")), 2)
        self.assertGreaterEqual(self.released(), 680)

    def test_never_promotes_wrong_device_or_bad_telemetry(self):
        self.put("device", "other")
        self.gate("wait", ok=False)
        self.assertEqual(self.events(), [])
        self.put("device", "coconut")
        self.put("battery/temp", "bad")
        self.put("role", "source")
        self.put("scenario", """[ "$n" -lt 135 ] || echo 353 >battery/temp
[ "$n" -lt 260 ] || echo sink >role""")
        self.gate("wait")
        self.assertGreaterEqual(self.released(), 560)

    def test_failing_knob_cannot_report_success(self):
        self.put("fail", "1 1326000")
        self.gate("wait", ok=False)
        self.gate("is-ready", ok=False)
        self.assertTrue(self.events()[-1].endswith("ut_fix_core_num 2 0"))

    def test_corrupt_state_is_data_and_forces_conservative_start(self):
        self.put("run/boot-power.state", "bad; touch unsafe")
        self.gate("wait")
        self.assertFalse((self.d / "unsafe").exists())
        self.assertIn("ut_fix_core_num 1 0", self.events()[2])

    def test_nonblocking_mark_keeps_early_boot_cheap(self):
        self.copy("android-boot-cpu-cap.sh", "early.sh")
        self.put("completed", 0)
        self.run_script("early.sh")
        self.assertEqual(self.events()[-1], "80 ut_fix_core_num 2 0")
        self.assertIn("phase=pending", self.gate("status").stdout)
        self.put("boot", "5" + BOOT[1:])
        self.run_script("early.sh")
        self.run_script("early.sh")
        self.assertEqual(self.events()[-1], "80 ut_fix_core_num 1 0")
        self.assertIn("prior_failures=1", self.gate("status").stdout)

    def test_parallel_safe_mode_and_native_callers_serialize(self):
        with subprocess.Popen(["/bin/sh", "bin/boot-power.sh", "wait"],
                              cwd=self.d, env=self.env) as other:
            self.gate("wait")
            self.assertEqual(other.wait(timeout=10), 0)
        self.assertEqual(len(self.events("ut_fix_core_num -1 -1")), 1)

    def test_supply_lost_before_native_launch_requires_fresh_window(self):
        self.gate("wait")
        self.put("vbus", 4200)
        self.gate("ready", ok=False)
        self.put("scenario", "echo 5100 >vbus")
        self.gate("wait")
        self.assertEqual(len(self.events("ut_fix_core_num -1 -1")), 2)
        self.assertGreaterEqual(int(self.events()[-1].split()[0]), 710)

    def test_long_sample_gap_and_heat_require_fresh_window(self):
        self.put("scenario", """if [ "$n" = 220 ]; then echo 280.0 0.0 >uptime;fi
if [ "$n" -ge 520 ] && [ "$n" -le 540 ];then echo 405 >battery/temp;else echo 360 >battery/temp;fi""")
        self.gate("wait")
        self.assertGreaterEqual(self.released(), 845)

    def test_disabled_protection_prevents_release(self):
        self.put("ppm/dlpt_limit", "PPM DLPT activate = 0")
        self.gate("wait", ok=False)
        self.assertFalse(self.events("ut_fix_core_num -1 -1"))
        self.assertIn("phase=pending", self.gate("status").stdout)

    def native(self, disk=False, missing=None, errors="0x0", mounted=True, role="host", rw="rw",
               internal=False, complete=True):
        self.copy("native/vsmart-native.sh", "hooks/30-vsmart-native.sh")
        if internal:
            (self.d / "config").mkdir(exist_ok=True)
            self.put("config/hdd-internal-overlay", "prepared")
            if complete:
                self.put("combined", "ok")
        self.exe("svc.sh", """read now rest <uptime
case "$1" in
 start|stop)
    echo "${now%.*} $1 $2" >>events
    echo "$1" >"run/$2" ;;
 status)
    if [ -f "run/$2" ] && grep -q '^start$' "run/$2";then echo "$2 running";else echo "$2 stopped";fi ;;
 *) exit 2 ;;
esac""")
        self.exe("hdd.sh", """case "$1" in
 mode) [ -f combined ] && echo internal ;;
 probe) echo probe >>events ;;
 status)
    if [ -f attached ]; then echo "mounted /dev/block/sda1"
    elif [ -f available ]; then echo "not mounted (/dev/block/sda1)"
    else echo "not mounted (absent)"; fi ;;
 mount)
    [ -f available ] || exit 1
    read now rest <uptime
    echo "${now%.*} mount disk" >>events
    mv available attached ;;
 *) exit 2 ;;
esac""")
        self.exe("pidof", "exit 0")
        self.exe("am", "exit 0")
        self.put("scenario", """if [ "$1" = 10 ] && [ -f radio-change ];then . ./radio-change; fi
if [ "$1" = 30 ] && [ -f checking ];then
    exit 88
elif [ "$1" = 30 ]; then
    touch checking
    if [ -f attached ];then mv attached gone;fi
fi""")
        if disk:
            self.put("attached" if mounted else "available", "")
            (self.d / "block/sda/device").mkdir(parents=True)
            self.put("block/sda/device/ioerr_cnt", errors)
            self.put("block/sda/device/state", "running")
            self.put("block/sda/size", "976773168")
            self.put("data_role", role)
            self.put("mounts", f"/dev/block/sda1 {self.d}/rootfs/admin/mnt/hdd fuseblk {rw},nosuid 0 0")
            for folder in ("library", "upload", "thumbs", "encoded-video", "profile", "backups"):
                p = self.d / "rootfs/admin/mnt/hdd/VsmartPool/immich" / folder
                p.mkdir(parents=True)
                if folder != missing:
                    (p / ".immich").touch()
        if (self.d / "config/immich-paused").exists():
            self.run_script("hooks/30-vsmart-native.sh")
            self.assertFalse((self.d / "checking").exists())
            return
        # A failing sleep ends this otherwise permanent service loop.
        result = self.run_script("hooks/30-vsmart-native.sh", ok=False)
        self.assertTrue((self.d / "checking").exists(), result.stderr)

    def test_camera_pause_keeps_local_photos_dns_and_storage_on_boot(self):
        (self.d / "config").mkdir(exist_ok=True)
        self.put("config/camera-paused", "")
        self.native(disk=True)
        starts = [e.split()[-1] for e in self.events() if " start " in e]
        self.assertEqual(starts, ["valkey", "postgres", "pihole", "camera-photo", "admin-sshd", "immich"])
        self.gate("is-ready")
        self.assertFalse(self.events("probe"))

    def test_both_pauses_start_only_dns_and_ssh_even_with_a_disk(self):
        (self.d / "config").mkdir(exist_ok=True)
        for flag in ["camera-paused", "immich-paused", "hdd-pool"]:
            self.put("config/" + flag, "")
        self.native(disk=True, mounted=False)
        starts = [e.split()[-1] for e in self.events() if " start " in e]
        self.assertEqual(starts, ["pihole", "admin-sshd"])
        self.assertFalse(self.events("mount disk"))
        self.assertFalse(self.events("probe"))
        self.gate("is-ready")

    def test_current_install_dispatches_after_dns_and_ssh_not_legacy_mount(self):
        release = "immich343-20261218"
        (self.d / release / "private").mkdir(parents=True)
        (self.d / "config").mkdir()
        self.put(release + "/.live-343", "live")
        self.put(release + "/private/autostart", "enrolled")
        for flag in ("immich-paused", "camera-paused", "hdd-maintenance"):
            self.put("config/" + flag, "")
        self.exe("immich343-boot.sh", '''
grep -q ' ready ' run/boot-power.state || exit 1
echo "new-immich $1" >> events
''')
        self.native(disk=True, mounted=False)
        self.assertEqual([e.split()[-1] for e in self.events() if " start " in e],
                         ["pihole", "admin-sshd"])
        self.assertEqual(self.events()[-1], "new-immich boot")
        self.assertFalse(self.events("mount disk"))

    def test_current_install_never_falls_back_to_retired_camera_or_database(self):
        (self.d / "immich343-20261218").mkdir()
        self.put("immich343-20261218/.live-343", "live")
        (self.d / "config").mkdir()
        self.put("config/immich-paused", "")
        self.native(disk=True, mounted=False)
        self.assertEqual([e.split()[-1] for e in self.events() if " start " in e],
                         ["pihole", "admin-sshd"])

    def test_only_a_mounted_pool_gets_the_idle_read(self):
        (self.d / "config").mkdir(exist_ok=True)
        self.put("config/hdd-pool", "prepared")
        # On this phone a background probe finishing interrupts ash's
        # builtin sleep. The 30-second wait must be a separate process.
        self.exe("toolbox", """if [ "${1##*/}" = sleep ] && [ "$2" = 30 ]; then
    echo 'separate wait' >>events
fi
exec "$@" """)
        self.native(disk=True)
        self.assertEqual(self.events("probe"), ["probe"])
        self.assertEqual(len(self.events("separate wait")), 2)
        self.assertEqual(len(self.events("start immich")), 1)
        self.assertEqual(len(self.events("stop immich")), 1)

    def test_native_launch_waits_and_starts_each_service_without_disk(self):
        self.native()
        launches = [e.split() for e in self.events() if " start " in e]
        self.assertEqual([e[-1] for e in launches],
                         ["valkey", "postgres", "pihole", "camera", "admin-sshd", "admin-history"])
        self.assertGreaterEqual(int(launches[0][0]), 404)
        self.assertEqual(len({e[0] for e in launches}), 6)
        self.gate("is-ready")

    def radio(self, link="down", wifi=1, airplane=0, address=""):
        self.put("wifi-link", link)
        self.put("wifi_on", wifi)
        self.put("airplane_mode_on", airplane)
        self.put("address", address)
        self.exe("settings", 'test "$1 $2" = "get global" && cat "$3"')
        self.exe("ip", 'test "$*" = "-o addr show dev wlan0 scope global" && cat address')
        self.exe("svc", """read now rest <uptime
grep -q ' ready ' run/boot-power.state || exit 2
echo "${now%.*} $*" >>events
if [ "$2" = disable ]; then
    echo 0 >wifi_on
    if [ -f disable-error ]; then exit 1; fi
else echo 1 >wifi_on; fi""")

    def test_disconnected_wifi_retries_once_after_services(self):
        self.radio()
        self.native()
        off, on = [e.split() for e in self.events() if " wifi " in e]
        self.assertEqual([off[2], on[2]], ["disable", "enable"])
        self.assertGreater(int(off[0]), int(self.events("start admin-history")[0].split()[0]))
        self.assertEqual(int(on[0]) - int(off[0]), 3)
        self.assertEqual((self.d / "wifi_on").read_text().strip(), "1")

    def test_wifi_restore_after_disable_command_error(self):
        self.radio()
        self.put("disable-error", "")
        self.native()
        self.assertEqual(len(self.events("wifi enable")), 1)
        self.assertEqual((self.d / "wifi_on").read_text().strip(), "1")
        self.gate("is-ready")

    def test_wifi_with_address_untouched_even_if_link_reports_down(self):
        self.radio(address="wlan0 inet 192.0.2.1/24 scope global")
        self.native()
        self.assertFalse(self.events("wifi disable"))

    def test_wifi_user_preference_respected(self):
        self.radio(wifi=0)
        self.native()
        self.assertFalse([e for e in self.events() if " wifi " in e])

    def test_wifi_airplane_mode_respected(self):
        self.radio(airplane=1)
        self.native()
        self.assertFalse([e for e in self.events() if " wifi " in e])

    def test_wifi_link_present_during_startup_cancels_retry(self):
        self.radio()
        self.put("radio-change", """if [ -f run/postgres ] && [ ! -f run/camera ];then
  echo up >wifi-link
else echo down >wifi-link;fi""")
        self.native()
        self.assertFalse(self.events("wifi disable"))

    def test_wifi_disabled_by_owner_during_service_launch_stays_off(self):
        self.radio()
        self.put("radio-change", "echo 0 >wifi_on")
        self.native()
        self.assertFalse([e for e in self.events() if " wifi " in e])
        self.assertEqual((self.d / "wifi_on").read_text().strip(), "0")

    def test_wifi_connected_at_release_skips_retry(self):
        self.radio(link="up")
        self.put("radio-change", "echo down >wifi-link")
        self.native()
        self.assertFalse(self.events("wifi disable"))

    def test_wifi_no_retry_on_service_restart_in_ready_boot(self):
        self.gate("wait")
        self.gate("ready")
        self.radio()
        self.native()
        self.assertFalse(self.events("wifi disable"))

    def test_wifi_uncertain_read_skips_retry(self):
        self.radio()
        self.exe("ip", "exit 1")
        self.native(disk=True)
        self.assertFalse(self.events("wifi disable"))
        self.assertEqual(len(self.events("start immich")), 1)

    def test_immich_only_with_library_then_stops_on_disconnect(self):
        self.native(disk=True)
        self.assertEqual(len(self.events("start immich")), 1)
        self.assertEqual(len(self.events("stop immich")), 1)

    def test_missing_marker_defers_immich(self):
        self.native(disk=True, missing="library")
        self.assertFalse(self.events("start immich"))

    def test_disk_errors_defer_immich(self):
        self.native(disk=True, errors="0x1")
        self.assertFalse(self.events("start immich"))

    def test_boot_hook_spawns_gate_without_delaying_firewall_or_repair(self):
        self.copy("android-startup.sh", "hooks/20-vsmart-server.sh")
        self.exe("toolbox", 'echo "$@" >> dispatch')
        for name in ("ip6tables", "iptables", "setprop", "log", "stop", "start"):
            self.exe(name, 'echo "$0 $*" >> messages')
        self.run_script("hooks/20-vsmart-server.sh")
        dispatch = (self.d / "dispatch").read_text().splitlines()
        self.assertTrue(any(s.endswith("/bin/boot-power.sh wait") for s in dispatch))
        self.assertTrue(any(s.endswith("20-vsmart-server.sh guard") for s in dispatch))
        self.assertIn("setprop persist.adb.tcp.port 5555", (self.d / "messages").read_text())
        self.assertEqual((self.d / "port").read_text(), "0\n")
        self.run_script("hooks/20-vsmart-server.sh", "apply")
        self.run_script("hooks/20-vsmart-server.sh", "repair")
        self.assertEqual(dispatch, (self.d / "dispatch").read_text().splitlines())

    def test_framework_restart_invalidates_ready_and_delays_next_release(self):
        self.gate("wait")
        self.gate("ready")
        self.put("starts", 2)
        self.gate("is-ready", ok=False)
        self.put("events", "")
        self.gate("wait")
        self.assertIn("ut_fix_core_num 1 0", self.events()[2])
        self.assertGreaterEqual(self.released(), 710)
        self.gate("ready")
        self.gate("is-ready")

    def test_auto_mount_enrolled_volume_after_core_services(self):
        self.native(disk=True, mounted=False)
        self.assertEqual(len(self.events("mount disk")), 1)
        self.assertLess(self.events().index(self.events("start admin-history")[0]),
                        self.events().index(self.events("mount disk")[0]))
        self.assertEqual(len(self.events("start immich")), 1)

    def test_phone_cannot_mount_while_a_usb_peripheral(self):
        self.native(disk=True, mounted=False, role="device")
        self.assertFalse(self.events("mount disk"))
        self.assertFalse(self.events("start immich"))

    def test_read_only_mount_never_starts_immich(self):
        self.native(disk=True, rw="ro")
        self.assertFalse(self.events("start immich"))

    def test_only_explicit_verified_combined_view_can_use_read_only_lower(self):
        self.native(disk=True, rw="ro", internal=True)
        self.assertTrue(self.events("start immich"))

    def test_combined_view_flag_is_insufficient(self):
        self.native(disk=True, rw="ro", internal=True, complete=False)
        self.assertFalse(self.events("start immich"))

    def test_errored_disk_is_not_mounted(self):
        self.native(disk=True, mounted=False, errors="0x2")
        self.assertFalse(self.events("mount disk"))
        self.assertFalse(self.events("start immich"))
