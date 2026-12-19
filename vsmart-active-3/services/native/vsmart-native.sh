#!/system/bin/sh
# Install as /data/adb/service.d/30-vsmart-native.sh, root, mode 0700.
# The flex fallback can run this as "sh 30-vsmart-native.sh" in safe mode.
[ "$(getprop ro.product.device)" = coconut ] || exit 1
[ "$(getprop ro.adb.secure)" = 1 ] || exit 1
R=/data/vsmart-native
B=/data/adb/magisk/busybox
S="sh $R/bin/svc.sh"
H="sh $R/bin/hdd.sh"
G="sh $R/bin/boot-power.sh"
release=$R/immich343-20261218
current() { [ -f "$release/.live-343" ] || [ -f "$release/private/autostart" ]; }
log=$R/logs/boot.log
mkdir -p "$R/logs"
say() { echo "$(date '+%F %T') $*" >> "$log"; }

# These two Magisk entries have their own nonblocking locks. Run them here as
# well for safe mode. The bridge stays idle until the camera receives a request.
camera_helpers() {
    for hook in /data/adb/service.d/26-vsmart-camera-thermal.sh /data/adb/service.d/27-vsmart-camera-access.sh; do
        if [ -x "$hook" ]; then sh "$hook"; fi
    done
    if ! pidof net.homelab.vsmartcamera >/dev/null; then
        am start-foreground-service --user 0 -n net.homelab.vsmartcamera/.MainService
    fi
}

# Android can stop associating during a low-power boot. Only consider a
# retry if the interface stays down through all six service starts.
wifi_down() {
    [ -r /sys/class/net/wlan0/operstate ] &&
        read -r link_state < /sys/class/net/wlan0/operstate &&
        [ "$link_state" = down ]
}
wifi_detached() {
    wifi_down || return 1
    plane=$("$B" timeout 4 /system/bin/settings get global airplane_mode_on) || return 1
    enabled=$("$B" timeout 4 /system/bin/settings get global wifi_on) || return 1
    [ "$plane" = 0 ] && [ "$enabled" = 1 ] || return 1
    addresses=$("$B" timeout 4 /system/bin/ip -o addr show dev wlan0 scope global) || return 1
    [ -z "$addresses" ] && wifi_down
}
retry_wifi() (
    $G is-ready && $G power && wifi_detached || exit 0
    say "Wi-Fi remained disconnected during startup, retrying once"
    # Scope the traps to this attempt. A failed disable can still have
    # switched the radio off. Leave the user's airplane mode in control.
    restore_radio() {
        [ "$("$B" timeout 4 /system/bin/settings get global airplane_mode_on)" != 1 ] || return 0
        "$B" timeout 8 /system/bin/svc wifi enable || say "Wi-Fi enable failed"
    }
    trap restore_radio EXIT
    trap 'exit 1' HUP INT TERM
    "$B" timeout 8 /system/bin/svc wifi disable && sleep 3
)

# The guard also runs independently from hook 20. Both callers share a lock.
# A lost supply or framework restart during the sequence requires a fresh wait.
launch() {
    $G wait || return 1
    say "starting native services after power check"
    retry=0
    if grep -q ' released ' "$R/run/boot-power.state" && wifi_detached; then retry=1; fi
    web=camera
    history=admin-history
    if [ -f "$R/config/camera-paused" ]; then
        # Photo HTTPS shares the camera listener. Keep it without starting
        # the capture bridge, camera site, device login or history worker.
        web=camera-photo
        history=
    fi
    if current; then
        # The 3.4.3 release owns its database, queue, proxy and both disks.
        # Never fall back to the legacy camera or HDD watcher on this phone.
        set -- pihole admin-sshd
    elif [ -f "$R/config/immich-paused" ]; then
        set -- pihole admin-sshd
        if [ "$web" = camera ]; then set -- "$@" camera admin-history; fi
    else
        set -- valkey postgres pihole "$web" admin-sshd $history
    fi
    for s in "$@"; do
        $G wait || return 1
        if [ "$s" = camera ]; then camera_helpers; fi
        $S start "$s" || return 1
        sleep 10 || return 1
        $S status "$s" | grep -q ' running' || return 1
        wifi_down || retry=0
    done
    $G ready
}
until launch >> "$log" 2>&1; do
    say "startup incomplete, retrying"
    sleep 15 || exit 1
done
if [ "$retry" = 1 ]; then retry_wifi >> "$log" 2>&1; fi

if current; then
    [ -f "$release/private/autostart" ] || exit 0
    [ -x "$R/bin/immich343-boot.sh" ] || { say "Missing Immich boot helper"; exit 1; }
    exec /system/bin/sh "$R/bin/immich343-boot.sh" boot </dev/null >>"$log" 2>&1
fi

# hdd.sh checks the enrolled UUID, stale mounts and the Immich bind. Before
# writing also require a powered host, the expected disk and a clean link.
disk_ok() {
    case "$1" in /dev/block/sd[a-z]1) disk=${1##*/}; disk=${disk%1} ;; *) return 1 ;; esac
    [ "$(cat "/sys/block/$disk/size")" = 976773168 ] &&
    [ "$(cat "/sys/block/$disk/device/state")" = running ] &&
    [ "$(cat "/sys/block/$disk/device/ioerr_cnt")" = 0x0 ]
}
library_ok() {
    mnt=$R/rootfs/admin/mnt/hdd
    if [ -f "$R/config/hdd-internal-overlay" ]; then
        # The helper checks the read-only disk, internal layer and marker
        # files. svc.sh verifies the full database inventory before exec.
        [ "$($H status)" = "mounted $1" ] && [ "$($H mode)" = internal ]
        return $?
    fi
    awk -v dev="$1" -v m="$mnt" '
        $1==dev && $2==m && $3=="fuseblk" && $4~/^rw(,|$)/ {ok=1}
        END {exit !ok}' /proc/mounts || return 1
    for dir in library upload thumbs encoded-video profile backups; do
        [ -f "$mnt/VsmartPool/immich/$dir/.immich" ] || return 1
    done
}
powered_host() {
    [ "$(cat /sys/class/dual_role_usb/dual-role-type_c_port0/data_role)" = host ] && $G power
}
check_immich() {
    link=$($H status) || link=unknown
    case "$link" in
        "mounted "*) ;;
        *)
            if $S status immich | grep -q ' running'; then
                say "HDD unavailable, stopping immich"
                $S stop immich || return 1
            fi
            powered_host || return 0
            case "$link" in
                "not mounted (/dev/block/"*) dev=${link#*\(}; disk_ok "${dev%\)}" || return 0 ;;
                "stale "*) ;; # Let hdd.sh clear only a vanished mount.
                *) return 0 ;;
            esac
            $H mount || return 1
            link=$($H status) || return 1 ;;
    esac
    case "$link" in "mounted "*) dev=${link#mounted } ;; *) return 1 ;; esac
    if ! disk_ok "$dev"; then
        if $S status immich | grep -q ' running'; then
            say "disk or link fault, stopping immich"
            $S stop immich
        fi
        return 1
    fi
    if ! $S status immich | grep -q ' running'; then
        powered_host && library_ok "$dev" || return 1
        say "starting immich"
        $S start immich || return 1
    fi
    if [ -f "$R/config/hdd-pool" ]; then
        # A slow USB read must not block the next fault check. hdd.sh
        # excludes overlapping probes and unmounts with a nonblocking lock.
        $H probe </dev/null &
    fi
}
while [ ! -f "$R/config/immich-paused" ]; do
    check_immich >> "$log" 2>&1
    # A probe finishing sends SIGCHLD. On this BusyBox build it returns
    # the shell's builtin sleep early. Run the timer in its own process.
    "$B" sleep 30 || exit 1
done
