#!/usr/bin/python3
"""Show the names and last handshakes of WireGuard peers on the Algo server."""

import argparse
from datetime import timedelta
from pathlib import Path
import subprocess
import sys
import time


PUBLIC_KEYS = Path("/opt/algo/configs/203.0.113.10/wireguard/.pki/public")
RECENT_SECONDS = 180
PROFILE_LABELS = {
    "android": "android (previous device)",
    "vsmart-active-3": "Vsmart Active 3",
    "second-phone": "Second phone",
}


def print_peers(key_dir, addresses, handshakes, now, show_all):
    names = {}
    for path in sorted(key_dir.iterdir()):
        if path.is_file() and not path.is_symlink():
            label = PROFILE_LABELS.get(path.name, path.name)
            names.setdefault(path.read_text().strip(), []).append(label)

    print(f"{'DEVICE / PROFILE':<28} {'VPN ADDRESS':<19} LAST HANDSHAKE")
    shown = 0
    for key, timestamp in sorted(handshakes.items(), key=lambda item: item[1], reverse=True):
        age = now - timestamp
        if not show_all and (not timestamp or not 0 <= age <= RECENT_SECONDS):
            continue
        label = " / ".join(names.get(key, ["Unlabelled"]))
        last = f"{timedelta(seconds=age)} ago" if timestamp else "never"
        print(f"{label:<28} {addresses.get(key, 'unknown'):<19} {last}")
        shown += 1
    if not shown:
        print("No configured peers." if show_all else "No handshakes in the last 3 minutes.")


def wg_field(field):
    output = subprocess.check_output(["/usr/bin/wg", "show", "wg0", field], text=True)
    return dict(line.split(maxsplit=1) for line in output.splitlines())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--all", action="store_true", help="include older and never-seen peers")
    args = parser.parse_args()
    addresses = wg_field("allowed-ips")
    handshakes = {key: int(value) for key, value in wg_field("latest-handshakes").items()}
    print_peers(PUBLIC_KEYS, addresses, handshakes, int(time.time()), args.all)


if __name__ == "__main__":
    try:
        main()
    except (OSError, subprocess.CalledProcessError) as error:
        sys.exit(f"Cannot read Algo peer status: {error}")
