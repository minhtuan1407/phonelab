"""Exercise the Android wrapper without access to real settings or input devices."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SERVICES = Path(__file__).resolve().parents[1]


class ScreenOffTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.env = dict(os.environ, PATH=f"{self.root}:{os.environ['PATH']}")
        self.flags = self.root / "config/screen-off"
        for p in (self.flags, self.root / "bin", self.root / "run"):
            p.mkdir(parents=True)
        (self.root / "bin/screen-off.jar").touch()
        self.initial = {"theater_mode_on": "0", "wake_gesture_enabled": "1",
                        "double_tap_to_wake": "1", "screen_brightness": "102"}
        for k, v in self.initial.items():
            (self.root / k).write_text(v)
        self.stub("getprop", """case "$1" in
ro.product.device) echo "${PHONE:-coconut}" ;;
ro.build.version.sdk) echo 29 ;;
ro.adb.secure) echo "${SECURE:-1}" ;;
init.svc.adbd) echo "${ADB:-running}" ;;
service.adb.tcp.port) echo 5555 ;;
sys.boot_completed) echo 1 ;;
*) exit 1 ;;
esac""")
        self.stub("settings", """if [ "${RESTRICT:-}" = yes ]; then
    [ "$(readlink /proc/$$/fd/2)" = /dev/null ] || exit 2
    if [ "$1" = put ]; then [ "$(readlink /proc/$$/fd/1)" = /dev/null ] || exit 2; fi
fi
case "$1" in
get) cat "$3";;
put) echo "$3" >>writes; test "${FAIL:-}" != "$3" || exit 1; printf "%s" "$4" >"$3";;
*) exit 1 ;;
esac""")
        self.stub("app_process", 'echo "$*" >>actions; test -s "$CLASSPATH" || true')
        self.stub("busybox", 'exec "$@"')
        source = SERVICES / "screen-off/screen-off.sh"
        self.sh = self.root / "screen-off.sh"
        self.sh.write_text(source.read_text().replace("/data/vsmart-native", str(self.root))
                           .replace("/data/adb/magisk/busybox", str(self.root / "busybox"))
                           .replace("/system/bin/", ""))

    def stub(self, name, script):
        p = self.root / name
        p.write_text("#!/bin/sh\n" + script + "\n")
        p.chmod(0o700)

    def invoke(self, command, **env):
        return subprocess.run(["sh", str(self.sh), command], env={**self.env, **env},
                              cwd=self.root, capture_output=True, timeout=5).returncode

    def values(self):
        return {k: (self.root / k).read_text() for k in self.initial}

    def test_disabled_no_effect(self):
        self.assertEqual(self.invoke("step"), 0)
        self.assertFalse((self.root / "actions").exists())
        self.assertEqual(self.values(), self.initial)

    def test_check_debug_access_before_suppressing_input(self):
        (self.flags / "enabled").touch()
        for case in (dict(PHONE="other"), dict(SECURE="0"), dict(ADB="stopped")):
            self.assertNotEqual(self.invoke("step", **case), 0)
        self.assertFalse((self.root / "actions").exists())
        self.assertEqual(self.values(), self.initial)

    def test_restart_and_ssh_pause(self):
        (self.flags / "enabled").touch()
        self.assertEqual(self.invoke("step"), 0)
        self.assertIn("ScreenOff watch", (self.root / "actions").read_text())
        self.assertEqual(list(self.values().values()), ["1", "0", "0", "1"])
        self.assertEqual(self.invoke("step"), 0)
        self.assertEqual(len((self.root / "writes").read_text().splitlines()), 4)
        (self.flags / "enabled").rename(self.flags / "paused")
        self.assertEqual(self.invoke("step"), 0)
        self.assertEqual(self.values(), self.initial)
        self.assertEqual(self.invoke("step"), 0)
        self.assertEqual(len((self.root / "writes").read_text().splitlines()), 8)

    def test_reject_bad_setting_without_writing(self):
        (self.flags / "enabled").touch()
        (self.root / "screen_brightness").write_text("null")
        self.assertNotEqual(self.invoke("step"), 0)
        self.assertFalse((self.root / "writes").exists())

    def test_restore_after_partial_failure(self):
        (self.flags / "enabled").touch()
        self.assertNotEqual(self.invoke("step", FAIL="double_tap_to_wake"), 0)
        self.assertFalse((self.root / "actions").exists())
        (self.flags / "enabled").rename(self.flags / "paused")
        self.assertEqual(self.invoke("step"), 0)
        self.assertEqual(self.values(), self.initial)

    def test_android_settings_does_not_inherit_private_log_descriptors(self):
        (self.flags / "enabled").touch()
        self.assertEqual(self.invoke("step", RESTRICT="yes"), 0)
        self.assertEqual(list(self.values().values()), ["1", "0", "0", "1"])
