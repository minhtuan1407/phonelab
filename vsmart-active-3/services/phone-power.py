#!/usr/bin/env python3
"""Read Vsmart Active 3 input and battery telemetry over an authorized LAN ADB link."""
import argparse
from datetime import datetime
import re
import subprocess
import time


TARGET = "192.168.50.55:5555"
INTERVAL = 10
PROBE = r"""
set -eu
test "$(getprop ro.product.device)" = coconut
test "$(getprop ro.adb.secure)" = 1
B=/data/adb/magisk/busybox
bat=/sys/class/power_supply/battery
port=/sys/class/dual_role_usb/dual-role-type_c_port0
power_role() {
    role=unknown
    read -r role 2>/dev/null < "$port/power_role" || role=unknown
    case "$role" in sink|source|none) echo "$role" ;; *) echo unknown ;; esac
}
before=$(power_role)
records=$("$B" dmesg 2>/dev/null | "$B" grep -E 'mt6370_dump_register: (VSYS = |CHG_EN = )' | "$B" tail -6)
# /proc/uptime counts deep sleep on this kernel. The log timestamps exclude it.
now=$("$B" awk 'NR==3 {
    if ($1=="now" && $2=="at" && $3~/^[0-9]+$/ && $4=="nsecs") printf "%.3f",$3/1000000000
    exit
}' /proc/timer_list 2>/dev/null || true)
adc=$(cat /sys/devices/platform/charger/ADC_Charger_Voltage 2>/dev/null || echo -1)
data=unknown
read -r data 2>/dev/null < "$port/data_role" || data=unknown
case "$data" in host|device|none) ;; *) data=unknown ;; esac
after=$(power_role)
test "$before" = "$after" || after=unknown
printf 'VSMART %s %s %s %s %s %s\n' "${now:-0}" "$(cat "$bat/capacity")" "$(cat "$bat/temp")" \
    "$adc" "$after" "$data"
printf '%s\n' "$records"
"""
HISTORY = r"""
changes() {
    "$B" grep -aE 'otg_tcp_notifier_call source vbus = |pd_tcp_notifier_call sink vbus |PD Notify HardReset' |
        "$B" tail -20
}
echo PREVIOUS
previous=/sys/fs/pstore/console-ramoops
if test -r "$previous"; then changes < "$previous"; fi
echo CURRENT
"$B" dmesg 2>/dev/null | changes
"""


def sample(history=False):
    device = ["adb", "-s", TARGET]
    if subprocess.run(device + ["get-state"], capture_output=True, timeout=4).stdout.strip() != b"device":
        subprocess.run(["adb", "connect", TARGET], capture_output=True, timeout=5, check=True)
    script = PROBE + HISTORY if history else PROBE
    return subprocess.run(device + ["shell", "-T", "su", "-c", "sh"], input=script,
                          text=True, capture_output=True, timeout=6, check=True).stdout


def events(data):
    """Show only timestamped power transitions. A negotiated limit is not a measurement."""
    result = []
    boot = None
    for line in data.splitlines():
        if line in ("PREVIOUS", "CURRENT"):
            boot = line.capitalize()
            continue
        event = re.match(r"^\[\s*(\d+\.\d+)\].*?(PD Notify HardReset|"
                         r"otg_tcp_notifier_call source vbus = (\d{1,5})mv|"
                         r"pd_tcp_notifier_call sink vbus (\d{1,5})mv)\b", line)
        if not boot or not event:
            continue
        label = "USB PD hard reset"
        if event[3]:
            mv = int(event[3])
            label = f"{mv / 1000:.3f} V output enabled" if mv else "output disabled"
        elif event[4]:
            mv = int(event[4])
            label = f"{mv / 1000:.3f} V input selected" if mv else "input removed"
        result.append(f"{boot} boot +{float(event[1]):.3f}s  {label}")
    return result


def render(data):
    header, _, records = data.partition("\n")
    match = re.fullmatch(r"VSMART (\d+(?:\.\d+)?) (\d+) (-?\d+) (-?\d+) "
                         r"(sink|source|none|unknown) (host|device|none|unknown)", header)
    if not match:
        raise ValueError("Missing Vsmart telemetry")
    now = float(match[1])
    soc, temp, adc = map(int, match.groups()[1:4])
    power, role = match.groups()[4:]
    if not 0 <= soc <= 100 or not -500 <= temp <= 1000:
        raise ValueError("Invalid battery data")
    battery = f"Battery {soc}%  {temp / 10:.1f} °C"
    direction = {"sink": "power in (sink)", "source": "power out (source)"}
    usb = f"USB {role}, {direction.get(power, 'power role unknown')}"
    # Host and sink can coexist. IBUS from the charger cannot measure OTG output.
    if power != "sink":
        return f"{usb} | USB current and power unavailable | {battery}"
    reading = status = None
    for line in records.splitlines():
        row = re.match(r"^\s*\[\s*(\d+(?:\.\d+)?)\].*mt6370_dump_register: (.*)$", line)
        if not row:
            continue
        stamp, fields = float(row[1]), row[2]
        if fields.startswith("VSYS = "):
            # Never pair a configured current limit or a different sample with VBUS.
            reading = status = None
            pair = re.search(r"VBAT = (\d+)mV, IBAT = (-?\d+)mA, IBUS = (\d+)mA, VBUS = (\d+)mV\b", fields)
            if pair and now > 0 and -0.5 <= now - stamp <= 2 * INTERVAL:
                vb, ib, amps, volts = map(int, pair.groups())
                if 2000 <= vb <= 5000 and abs(ib) <= 10000 and amps <= 6000 and 0 < volts <= 22000:
                    reading = stamp, vb, ib, amps, volts
        elif reading and 0 <= stamp - reading[0] < 1:
            state = re.search(r"CHG_STATUS = ([a-zA-Z0-9_ -]+),", fields)
            if state:
                status = state[1]
    if not reading:
        voltage = f"{adc / 1000:.3f} V (ADC)" if 0 < adc <= 22000 else "voltage unavailable"
        return f"{usb} | Input {voltage} | current and power unavailable | {battery}"
    stamp, vb, ib, amps, volts = reading
    return (f"{usb} | Input {volts / 1000:.3f} V  {amps / 1000:.3f} A  {volts * amps / 1e6:.2f} W | "
            f"{battery}  {vb / 1000:.3f} V  {ib / 1000:.3f} A | "
            f"{status or 'status unknown'} | sample age {max(0, now - stamp):.1f}s")


def run(count, history=False):
    while True:
        try:
            data = sample(history)
            line = render(data.partition("\nPREVIOUS\n")[0])
            if history:
                line += "\n" + "\n".join(events(data) or ["No retained USB power events."])
            result = 0
        except (OSError, ValueError, subprocess.SubprocessError):
            line = f"Vsmart unavailable. Check LAN and authorized ADB access to {TARGET}."
            result = 1
        print(datetime.now().strftime("%H:%M:%S"), line, flush=True)
        if count is not None:
            count -= 1
            if count == 0:
                return result
        time.sleep(INTERVAL)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--watch", action="store_true", help="sample every 10 seconds until Ctrl+C")
    mode.add_argument("--events", action="store_true", help="one reading plus retained USB power transitions")
    mode.add_argument("--count", type=int, default=1, help="number of readings (default 1)")
    args = parser.parse_args()
    if args.count < 1:
        parser.error("--count must be positive")
    try:
        raise SystemExit(run(None if args.watch else args.count, args.events))
    except KeyboardInterrupt:
        pass
