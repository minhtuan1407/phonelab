#!/system/bin/sh
# Install as /data/adb/service.d/20-vsmart-server.sh after verifying this phone.
set -eu
umask 077

vsmart_mode=${1:-boot}
vsmart_lan_cidr=192.168.50.0/24
vsmart_chain=VSMART_SERVER
vsmart_state=/data/adb/vsmart-server
vsmart_busybox=/data/adb/magisk/busybox

[ "$(getprop ro.product.device)" = coconut ] || exit 1
[ "$(getprop ro.adb.secure)" = 1 ] || exit 1

# The flex fallback also calls this hook when Magisk skips post-fs-data.
# Start in parallel so neither the firewall nor authenticated ADB has to wait.
if [ "$vsmart_mode" = boot ] && [ -x /data/vsmart-native/bin/boot-power.sh ]; then
    "$vsmart_busybox" setsid /system/bin/sh /data/vsmart-native/bin/boot-power.sh wait </dev/null >/dev/null 2>&1 &
fi

# Touch only this project's chain. Existing Android firewall rules still apply.
vsmart_configure_family() {
    "$1" -w 5 -N "$vsmart_chain" 2>/dev/null || true
    "$1" -w 5 -F "$vsmart_chain" || return
    "$1" -w 5 -A "$vsmart_chain" -i lo -j RETURN || return
    if [ "$1" = iptables ]; then
        "$1" -w 5 -A "$vsmart_chain" -s "$vsmart_lan_cidr" -j RETURN || return
    fi
    for vsmart_port in 22 53 80 443 18080 18443 2283 8080 9922 5555; do
        "$1" -w 5 -A "$vsmart_chain" -p tcp --dport "$vsmart_port" -j DROP || return
    done
    # The final rule is a completion marker for this ordered installation.
    "$1" -w 5 -A "$vsmart_chain" -p udp --dport 53 -j DROP
}

vsmart_attach_family() {
    if "$1" -w 5 -C INPUT -j "$vsmart_chain" 2>/dev/null; then
        return 0
    else
        vsmart_check=$?
        [ "$vsmart_check" -eq 1 ] || return "$vsmart_check"
    fi
    "$1" -w 5 -I INPUT 1 -j "$vsmart_chain"
}

vsmart_repair_family() {
    if "$1" -w 5 -C "$vsmart_chain" -p udp --dport 53 -j DROP 2>/dev/null; then
        :
    else
        vsmart_check=$?
        [ "$vsmart_check" -eq 1 ] || return "$vsmart_check"
        vsmart_configure_family "$1" || return
    fi
    # Add ports introduced after the initial installation without flushing a live chain.
    for vsmart_port in 22 80 443 18080 18443; do
        if "$1" -w 5 -C "$vsmart_chain" -p tcp --dport "$vsmart_port" -j DROP 2>/dev/null; then
            continue
        else
            vsmart_check=$?
            [ "$vsmart_check" -eq 1 ] || return "$vsmart_check"
        fi
        "$1" -w 5 -A "$vsmart_chain" -p tcp --dport "$vsmart_port" -j DROP || return
    done
    vsmart_attach_family "$1"
}

vsmart_camera_ports() {
    if [ -x "$vsmart_state/camera-ports.sh" ]; then
        /system/bin/sh "$vsmart_state/camera-ports.sh"
    fi
}

case "$vsmart_mode" in
    guard)
        mkdir -p "$vsmart_state"
        chmod 700 "$vsmart_state"
        # Android sh may close inherited descriptors in external commands.
        # Let BusyBox own the file lock while it supervises the worker instead.
        exec "$vsmart_busybox" flock -n "$vsmart_state/firewall.lock" /system/bin/sh "$0" guard-locked
        ;;
    guard-locked)
        while :; do
            for vsmart_family in iptables ip6tables; do
                if ! vsmart_repair_family "$vsmart_family"; then
                    log -t VsmartServer 'Firewall guard repair failed; will retry' || true
                fi
            done
            vsmart_camera_ports || log -t VsmartServer "Camera port repair failed"
            sleep 15
        done
        ;;
    repair)
        for vsmart_family in iptables ip6tables; do
            vsmart_repair_family "$vsmart_family"
        done
        vsmart_camera_ports
        exit 0 ;;
    boot|apply) ;;
    *) exit 2 ;;
esac

for vsmart_family in iptables ip6tables; do
    vsmart_configure_family "$vsmart_family"
    vsmart_attach_family "$vsmart_family"
done
vsmart_camera_ports || log -t VsmartServer 'Camera port repair failed; guard will retry' || true

# Keep later Android INPUT resets from permanently removing the policy.
if [ "$vsmart_mode" = boot ]; then
    "$vsmart_busybox" setsid /system/bin/sh "$0" guard </dev/null >/dev/null 2>&1 &
fi

# Establish filtering before allowing low ports or waiting for boot receivers.
printf '0\n' > /proc/sys/net/ipv4/ip_unprivileged_port_start

if [ "$vsmart_mode" = boot ]; then
    vsmart_boot_poll=0
    while [ "$(getprop sys.boot_completed)" != 1 ]; do
        vsmart_boot_poll=$((vsmart_boot_poll + 1))
        [ "$vsmart_boot_poll" -lt 300 ] || exit 1
        sleep 1
    done
fi

# RSA authentication remains required. The boot hook runs outside adbd.
setprop persist.adb.tcp.port 5555
if [ "$vsmart_mode" = boot ] && [ "$(getprop service.adb.tcp.port)" != 5555 ]; then
    setprop service.adb.tcp.port 5555
    stop adbd
    start adbd
fi

# Physical input is optional. Always establish authenticated ADB first.
vsmart_screen=/data/vsmart-native/bin/screen-off.sh
if [ "$vsmart_mode" = boot ] && [ -x "$vsmart_screen" ]; then
    "$vsmart_busybox" setsid /system/bin/sh "$vsmart_screen" guard </dev/null >/dev/null 2>&1 &
fi
