"""Only simulated charger samples. USB input current differs from the cell current."""
import importlib.util
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("power", Path(__file__).resolve().parents[1] / "phone-power.py")
power = importlib.util.module_from_spec(spec)
spec.loader.exec_module(power)

RECORD = """VSMART 659.3 86 310 4882 sink device
[  652.816110] driver mt6370_dump_register: ICHG = 3000mA, AICR = 3000mA
[  652.816140] driver mt6370_dump_register: VSYS = 4360mV, VBAT = 4165mV, IBAT = 0mA, IBUS = 100mA, VBUS = 4975mV
[  652.816160] driver mt6370_dump_register: CHG_EN = 1, CHG_STATUS = done, CHG_STAT = 0x80
"""


class InputPower(unittest.TestCase):
    def test_kernel_clock_follows_log_timestamps_after_suspend(self):
        # Uptime may include hours asleep. dmesg uses the monotonic clock here.
        with tempfile.TemporaryDirectory() as path:
            root = Path(path)
            (root / "uptime").write_text("9201.11 44080.00\n")
            (root / "capacity").write_text("86\n")
            (root / "temp").write_text("310\n")
            (root / "adc").write_text("4882\n")
            (root / "records").write_text(RECORD)
            (root / "power_role").write_text("sink\n")
            (root / "data_role").write_text("host\n")
            helper = root / "busybox"
            helper.write_text('#!/bin/sh\nif [ "$1" = dmesg ]; then cat records; else exec "$@"; fi\n')
            helper.chmod(0o700)
            script = """getprop() { if [ "$1" = ro.adb.secure ]; then echo 1; else echo coconut; fi; }
""" + power.PROBE.replace("/proc/", "./").replace("/data/adb/magisk/busybox", "./busybox").replace(
                "/sys/class/power_supply/battery", ".").replace("/sys/devices/platform/charger/ADC_Charger_Voltage", "adc")
            script = script.replace("/sys/class/dual_role_usb/dual-role-type_c_port0", ".")
            for ticks, expected in (("659300000000", "sample age 6.5s"), ("?", "unavailable")):
                (root / "timer_list").write_text(f"Timer List Version: v0.8\nHRTIMER_MAX_CLOCK_BASES: 4\nnow at {ticks} nsecs\n")
                probe = subprocess.run(["sh"], cwd=root, input=script, capture_output=True, text=True, check=True)
                self.assertIn(expected, power.render(probe.stdout))
                self.assertIn("USB host", power.render(probe.stdout))
            (root / "timer_list").write_text("Timer List\nClock bases\nnow at 659300000000 nsecs\n")
            helper.write_text('#!/bin/sh\nif [ "$1" = dmesg ]; then echo source > power_role; cat records; else exec "$@"; fi\n')
            probe = subprocess.run(["sh"], cwd=root, input=script, capture_output=True, text=True, check=True)
            self.assertIn("power role unknown", power.render(probe.stdout))
            self.assertNotIn("0.50 W", power.render(probe.stdout))
            probe = subprocess.run(["sh"], cwd=root, input=script, capture_output=True, text=True, check=True)
            self.assertIn("power out (source)", power.render(probe.stdout))

    def test_usb_host_can_receive_or_supply_power(self):
        host = RECORD.replace("sink device", "sink host")
        self.assertIn("USB host", power.render(host))
        self.assertIn("power in (sink)", power.render(host))
        self.assertIn("0.50 W", power.render(host))
        self.assertIn("USB device", power.render(RECORD))
        for role, label in (("source", "power out (source)"), ("none", "power role unknown"),
                            ("unknown", "power role unknown")):
            line = power.render(host.replace("sink host", role + " host"))
            self.assertIn(label, line)
            self.assertNotIn("Input", line)
            self.assertNotIn("0.100 A", line)
            self.assertNotIn("0.50 W", line)
            self.assertNotIn("done", line)
            self.assertIn("86%", line)

    def test_unsupported_role_labels_are_never_echoed(self):
        with self.assertRaises(ValueError):
            power.render(RECORD.replace("sink device", "private text"))

    def test_events_show_brief_source_between_samples_and_separate_boot(self):
        logs = RECORD + """PREVIOUS
[   12.628906] tid PD Notify HardReset
CURRENT
[ 2481.258538] tid otg_tcp_notifier_call source vbus = 5000mv
[ 2482.272842] tid otg_tcp_notifier_call source vbus = 0mv
[ 2483.037316] tid pd_tcp_notifier_call sink vbus 5000mv 1500ma type(3) private
[ 2483.037400] stray text source vbus = 500000mv
"""
        events = power.events(logs)
        self.assertEqual(len(events), 4)
        self.assertIn("Previous boot +12.629s", events[0])
        self.assertIn("USB PD hard reset", events[0])
        self.assertIn("Current boot +2481.259s", events[1])
        self.assertIn("5.000 V output enabled", events[1])
        self.assertIn("output disabled", events[2])
        self.assertIn("5.000 V input", events[3])
        self.assertNotIn("1.500 A", str(events))
        self.assertNotIn("private", str(events))
        self.assertEqual(power.events(RECORD), [])

    def test_paired_input_not_a_limit_or_battery_current(self):
        line = power.render(RECORD)
        for part in ("4.975 V", "0.100 A", "0.50 W", "86%", "31.0 °C", "4.165 V", "0.000 A", "done"):
            self.assertIn(part, line)
        self.assertNotIn("3.000 A", line)

    def test_latest_and_signed_battery(self):
        sample = RECORD.splitlines()[2].replace("652.816140", "658.81").replace(
            "IBUS = 100", "IBUS = 0").replace("IBAT = 0", "IBAT = -250")
        line = power.render(RECORD + sample)
        for part in ("0.000 A", "-0.250 A", "0.00 W"):
            self.assertIn(part, line)
        self.assertNotIn("done", line)

    def test_stale_incomplete_or_impossible_measurements_are_unknown(self):
        for data in (RECORD.splitlines()[0], RECORD.replace("659.3", "900.0"),
                     RECORD.replace("659.3", "300.0"), RECORD.replace("IBUS = 100mA", "IBUS = 4294967295mA"),
                     RECORD.replace("VBUS = 4975mV", "VBUS = 0mV"),
                     RECORD.replace("100mA", "100uA")):
            with self.subTest(data=data):
                line = power.render(data)
                self.assertIn("4.882 V", line)
                self.assertIn("unavailable", line)
                self.assertNotIn("0.00 W", line)
                self.assertNotIn("done", line)

    def test_invalid_headers_do_not_echo_contents(self):
        for malformed in ("", "private log", "VSMART x 100 20 1", "VSMART 45 110 300 4500 sink host"):
            with self.assertRaises(ValueError):
                power.render(malformed)

    def test_broken_new_record_does_not_reuse_old_current(self):
        sample = RECORD.splitlines()[2].replace("652.816140", "658.81").replace("IBUS", "other")
        line = power.render(RECORD.replace("4882", "-1") + sample)
        self.assertIn("voltage unavailable", line)
        self.assertNotIn("0.100 A", line)
        self.assertNotIn("done", line)

    def test_only_reconnects_to_reserved_target(self):
        offline = subprocess.CompletedProcess([], 1, b"")
        ok = subprocess.CompletedProcess([], 0, RECORD)
        with patch.object(power.subprocess, "run", side_effect=[offline, ok, ok]) as call:
            self.assertEqual(power.sample(), RECORD)
            self.assertEqual(call.call_args_list[1].args[0], ["adb", "connect", power.TARGET])
            for invocation in call.call_args_list:
                self.assertIn("192.168.50.55:5555", invocation.args[0])
                self.assertLessEqual(invocation.kwargs["timeout"], 6)

    def test_watch_recovers_after_timeout_and_allows_interruption(self):
        with patch.object(power, "sample", side_effect=[subprocess.TimeoutExpired("adb", 6), RECORD]), \
                patch.object(power.time, "sleep", side_effect=[None, KeyboardInterrupt]) as sleep, \
                patch("builtins.print") as show:
            with self.assertRaises(KeyboardInterrupt):
                power.run(None)
            self.assertEqual([c.args for c in sleep.call_args_list], [(10,), (10,)])
            self.assertIn("unavailable", str(show.call_args_list[0]))
            self.assertIn("0.50 W", str(show.call_args_list[1]))

    def test_count_loop_recovers_and_does_not_sleep_at_end(self):
        with patch.object(power, "sample", side_effect=[ValueError("do not echo"), RECORD]) as call, \
                patch.object(power.time, "sleep") as sleep, patch("builtins.print") as show:
            self.assertEqual(power.run(2), 0)
            self.assertEqual(call.call_count, 2)
            self.assertEqual(sleep.call_count, 1)
            self.assertNotIn("do not echo", str(show.call_args_list))
            self.assertIn("0.50 W", str(show.call_args_list))
