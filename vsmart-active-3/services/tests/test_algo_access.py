import os
from pathlib import Path
import subprocess
import tempfile
import unittest


HOOK = Path(__file__).resolve().parents[1] / "android-algo-access.sh"


class AlgoRecoveryTests(unittest.TestCase):
    def test_paused_camera_does_not_reopen_vpn_https(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            hooks = root / "algo"
            marker = root / "paused"
            hooks.write_text(HOOK.read_text().replace("/data/vsmart-native/config/camera-paused", str(marker)))
            for command, body in {
                "iptables": 'case " $* " in *" -C "*) exit 1;; esac\necho "$*" >> "$EVENTS"',
                "ip": 'echo "37: tun0 inet 10.77.0.12/32 scope global"',
            }.items():
                stub = root / command
                stub.write_text("#!/bin/sh\n" + body + "\n")
                stub.chmod(0o700)
            log = root / "events"
            env = dict(os.environ, PATH=str(root) + ":" + os.environ["PATH"], EVENTS=str(log))
            for paused in (True, False):
                if paused:
                    marker.touch()
                else:
                    marker.unlink()
                log.write_text("")
                subprocess.run(["sh", hooks], env=env, check=True)
                rules = log.read_text()
                self.assertIn("-i tun+ -d 10.77.0.12/32", rules)
                self.assertNotIn("-d 10.77.0.9/32", rules)
                self.assertIn("--dport 22 -j RETURN", rules)
                # The current Immich boot helper adds these after its disk
                # checks, restricted to both tunnel addresses and interface.
                self.assertNotIn("--dport 2283 ", rules)
                self.assertNotIn("--dport 2284 ", rules)
                self.assertIn("-A VSMART_ALGO -j DROP", rules)
                self.assertEqual("--dport 18443 " in rules, not paused)
                self.assertEqual("--dport 443 -j REDIRECT" in rules, not paused)

    def test_restore_only_the_missing_android_split_route(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            events = root / "events"
            commands = {
                "iptables": "exit 0",
                "ip": """case "$*" in
                    "-o -4 addr show") echo "34: tun2 inet 10.77.0.12/32 scope global" ;;
                    "-4 route show table tun2") echo "$ROUTES"; exit "$RC" ;;
                    "-4 route add "*) echo "$*" >> "$EVENTS" ;;
                    *) exit 1 ;;
                esac""",
                "dumpsys": 'echo "$ANDROID"',
                "log": "exit 0",
            }
            for command, body in commands.items():
                stub = root / command
                stub.write_text("#!/bin/sh\n" + body + "\n")
                stub.chmod(0o755)
            route = "10.77.0.0/16 -> 0.0.0.0 tun2"
            env = dict(os.environ, PATH=str(root) + ":" + os.environ["PATH"], EVENTS=str(events),
                       ANDROID=f"InterfaceName: tun2 Routes: [ {route} ]", ROUTES="", RC="0")

            def run(**changes):
                subprocess.run(["sh", HOOK], env={**env, **changes}, check=True)

            run(ROUTES="10.77.0.0/16 dev tun2 scope link")
            run(ROUTES="default dev tun2")
            run(RC="1")
            run(ANDROID="")
            run(ANDROID=env["ANDROID"].replace("tun2", "tun20"))
            run(ANDROID=env["ANDROID"].replace("tun2 ]", "tun20 ]"))
            self.assertFalse(events.exists())
            run()
            self.assertEqual(events.read_text().splitlines(), [
                "-4 route add 10.77.0.0/16 dev tun2 table tun2",
            ])

    def test_only_the_selected_missing_tunnel_starts_and_retries_are_limited(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            hook = root / "hook"
            hook.write_text(HOOK.read_text().replace("/dev/.vsmart-algo-retry", str(root / "retry")))
            events = root / "events"
            commands = {
                "iptables": "exit 0",
                "ip": 'echo "$INTERFACES"',
                "getprop": 'case "$1" in sys.boot_completed) echo 1;; sys.user.0.ce_available) echo "$UNLOCKED";; esac',
                "settings": 'echo "$ALWAYS_ON"',
                "log": "exit 0",
                "cmd": 'echo "$*" >> "$EVENTS"',
                "am": 'echo "$*" >> "$EVENTS"',
            }
            for command, body in commands.items():
                stub = root / command
                stub.write_text("#!/bin/sh\n" + body + "\n")
                stub.chmod(0o755)

            env = dict(os.environ, PATH=str(root) + ":" + os.environ["PATH"], EVENTS=str(events),
                       ALWAYS_ON="com.wireguard.android", UNLOCKED="true", INTERFACES="")

            def run(**changes):
                subprocess.run(["sh", hook], env={**env, **changes}, check=True)

            run(INTERFACES="37: tun2 inet 10.77.0.12/32 scope global")
            run(ALWAYS_ON="another.vpn")
            run(UNLOCKED="false")
            self.assertFalse(events.exists())

            run(INTERFACES="38: tun0 inet 10.77.0.120/32 scope global")
            run()
            self.assertEqual(events.read_text().splitlines(), [
                "deviceidle tempwhitelist -u 0 -d 30000 com.wireguard.android",
                "startservice --user 0 -a android.net.VpnService -p com.wireguard.android",
            ])
