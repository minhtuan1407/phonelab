#!/system/bin/sh
# The SSH chroot can rename enabled to paused under /native/config/screen-off.
set -eu
umask 077
R=/data/vsmart-native
B=/data/adb/magisk/busybox
D=$R/config/screen-off
export CLASSPATH=$R/bin/screen-off.jar
[ "$(getprop ro.product.device)" = coconut ] || exit 1
[ "$(getprop ro.build.version.sdk)" = 29 ] || exit 1
[ "$(getprop ro.adb.secure)" = 1 ] || exit 1
[ -d "$D" ] && [ ! -L "$D" ] && [ -f "$CLASSPATH" ] || exit 1

# Android passes these descriptors through Binder. system_server cannot
# write a private Magisk log. Getters return their result through a pipe.
setting() {
    if [ "$1" = put ]; then
        "$B" timeout 8 /system/bin/settings "$@" >/dev/null 2>&1
    else
        "$B" timeout 8 /system/bin/settings "$@" 2>/dev/null
    fi
}
change() {
    was=$(setting get "$1" "$2") || return 1
    [ "$was" != "$3" ] || return 0
    setting put "$1" "$2" "$3" || return 1
    [ "$(setting get "$1" "$2")" = "$3" ]
}
original() {
    if [ -f "$D/original" ]; then
        read -r theater wake double brightness rest < "$D/original" || exit 1
        [ -z "$rest" ] || exit 1
    else
        [ ! -e "$D/applied" ] || exit 1
        theater=$(setting get global theater_mode_on)
        wake=$(setting get secure wake_gesture_enabled)
        double=$(setting get secure double_tap_to_wake)
        brightness=$(setting get system screen_brightness)
    fi
    for value in "$theater" "$wake" "$double"; do
        case "$value" in 0|1) ;; *) exit 1;; esac
    done
    case "$brightness" in ''|*[!0-9]*) exit 1;; esac
    [ "$brightness" -le 255 ] || exit 1
    if [ ! -f "$D/original" ]; then
        printf '%s %s %s %s\n' "$theater" "$wake" "$double" "$brightness" > "$D/original.new"
        mv "$D/original.new" "$D/original"
    fi
}
preferences() {
    change global theater_mode_on "$1"
    change secure wake_gesture_enabled "$2"
    change secure double_tap_to_wake "$3"
    change system screen_brightness "$4"
}
step() {
    [ "$(getprop sys.boot_completed)" = 1 ] || exit 1
    if [ -f "$D/paused" ]; then
        if [ -f "$D/applied" ]; then
            original
            preferences "$theater" "$wake" "$double" "$brightness"
            mv "$D/applied" "$D/restored"
        fi
        exit 0
    fi
    [ -f "$D/enabled" ] || exit 0
    [ "$(getprop init.svc.adbd)" = running ] || exit 1
    [ "$(getprop service.adb.tcp.port)" = 5555 ] || exit 1
    original
    [ -f "$D/applied" ] || : > "$D/applied"
    preferences 1 0 0 1
    exec /system/bin/app_process /system/bin ScreenOff watch
}

case "${1:-status}" in
    guard) exec "$B" flock -n "$R/run/screen-off.lock" /system/bin/sh "$0" locked ;;
    locked)
        while :; do
            if [ -f "$D/enabled" ] || [ -f "$D/applied" ]; then
                /system/bin/sh "$0" step || log -t VsmartScreen 'Screen guard needs retry'
            fi
            sleep 5
        done ;;
    step) step ;;
    status) exec /system/bin/app_process /system/bin ScreenOff status ;;
    *) exit 2 ;;
esac
