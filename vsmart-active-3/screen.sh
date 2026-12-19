#!/usr/bin/env bash
set -euo pipefail

project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
tool_dir="$project_dir/cache/android-tools"
adb_bin=${VSMART_ADB:-$tool_dir/platform-tools/adb}
scrcpy_bin=${VSMART_SCRCPY:-$tool_dir/scrcpy-linux-x86_64-v5.0.1/scrcpy}

if [[ ! -x "$adb_bin" ]]; then
    adb_bin=$(command -v adb) || {
        printf '%s\n' 'Install Android platform-tools or set VSMART_ADB.' >&2
        exit 1
    }
fi
if [[ ! -x "$scrcpy_bin" ]]; then
    scrcpy_bin=$(command -v scrcpy) || {
        printf '%s\n' 'Install scrcpy or set VSMART_SCRCPY.' >&2
        exit 1
    }
fi

serial=${VSMART_SERIAL:-}
if [[ -z "$serial" && -z "${VSMART_IP:-}" ]]; then
    usb_serial=$("$adb_bin" -d get-serialno 2>/dev/null || true)
    if [[ -n "$usb_serial" ]]; then
        product=$("$adb_bin" -s "$usb_serial" shell getprop ro.product.device 2>/dev/null || true)
        if [[ "$product" == coconut ]]; then
            serial=$usb_serial
        fi
    fi
fi

if [[ -z "$serial" ]]; then
    phone_ip=${VSMART_IP:-}
    if [[ -z "$phone_ip" ]]; then
        ssh_config=${VSMART_SSH_CONFIG:-$HOME/.ssh/vsmart_active3.conf}
        phone_ip=$(ssh -G -F "$ssh_config" vsmart-home-server 2>/dev/null | awk '$1 == "hostname" {print $2}' || true)
    fi
    if [[ -z "$phone_ip" ]]; then
        printf '%s\n' 'Connect the Vsmart by USB or set VSMART_IP for Wi-Fi ADB.' >&2
        exit 1
    fi
    serial="$phone_ip:5555"
    "$adb_bin" connect "$serial" >/dev/null
fi

product=$("$adb_bin" -s "$serial" shell getprop ro.product.device)
if [[ "$product" != coconut ]]; then
    printf '%s\n' 'The selected ADB device is not a Vsmart Active 3.' >&2
    exit 1
fi
"$adb_bin" -s "$serial" shell input keyevent KEYCODE_WAKEUP

if [[ $# -eq 0 && -z "${VSMART_IP:-}" && -z "${VSMART_SERIAL:-}" ]] && command -v xdotool >/dev/null; then
    window=$(xdotool search --onlyvisible --name '^Vsmart Active 3$' 2>/dev/null | tail -n 1 || true)
    if [[ -n "$window" ]] && xdotool windowactivate "$window"; then
        exit 0
    fi
fi

exec env ADB="$adb_bin" "$scrcpy_bin" -s "$serial" \
    --no-audio --hwdec=disabled --max-size=1280 --max-fps=30 \
    --window-width=420 --window-title='Vsmart Active 3' "$@"
