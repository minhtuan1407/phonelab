#!/system/bin/sh
# Classify initial camera TLS connections in the phone's mangle table.
set -efu
umask 077
state=/data/adb/vsmart-server
bb=/data/adb/magisk/busybox
chain=VSMART_CAMERA_DEVICE

# Read the whole private policy before returning a single result.
# A nonempty argument selects only the role of the given address.
read_policy() {
    [ -f "$state/camera-devices" ] && [ -r "$state/camera-devices" ] || return 1
    "$bb" head -c 4097 "$state/camera-devices" 2>/dev/null |
        LC_ALL=C "$bb" tr -c 'a-z0-9: \012' '?' |
        "$bb" awk -v wanted="$1" '
            {
                if (NR > 128 || NF != 2 || $0 != $1 " " $2 || ($1 != "user" && $1 != "admin") ||
                    length($2) != 17 || split($2, octet, ":") != 6 ||
                    octet[1] !~ /^[0-9a-f][02468ace]$/ || $2 == "00:00:00:00:00:00" || $2 in roles) {
                    invalid = 1
                    exit
                }
                for (i = 1; i <= 6; i++) {
                    if (octet[i] !~ /^[0-9a-f][0-9a-f]$/) { invalid = 1; exit }
                }
                roles[$2] = $1
                records[NR] = $0
            }
            END {
                if (invalid) exit 1
                if (wanted != "") print (wanted in roles ? roles[wanted] : "none")
                else for (i = 1; i <= NR; i++) print records[i]
            }'
}

case "${1:-apply}" in
    role)
        [ "$#" = 2 ] && [ -n "$2" ] || exit 2
        read_policy "$2"
        exit ;;
    apply)
        [ "$(getprop ro.product.device)" = coconut ] || exit 1
        exec "$bb" flock -n "$state/camera-device-rules.lock" /system/bin/sh "$0" apply-locked ;;
    apply-locked) ;;
    *) exit 2 ;;
esac

ipt() { iptables -w 5 -t mangle "$@" 2>/dev/null; }
mark_rule() {
    case "$2" in
        user) mark=0x10000000/0x30000000 ;;
        admin) mark=0x20000000/0x30000000 ;;
        *) return 1 ;;
    esac
    ipt "$1" "$chain" -m mac --mac-source "$3" -j CONNMARK --set-xmark "$mark"
}

current=$(ipt -S "$chain") || { ipt -N "$chain"; current=''; }
count=$(printf '%s\n' "$current" | "$bb" awk '$1 == "-A" {n++} END {print n+0}')
records=$(read_policy '') || records=''
# Only the validated role and MAC tokens can enter the positional parameters.
set -- $records
matches() {
    [ "$count" -eq "$(( $# / 2 ))" ] || return 1
    while [ "$#" -gt 0 ]; do
        mark_rule -C "$1" "$2" || return 1
        shift 2
    done
}
if ! matches "$@"; then
    ipt -F "$chain"
    while [ "$#" -gt 0 ]; do
        if ! mark_rule -A "$1" "$2"; then ipt -F "$chain"; exit 1; fi
        shift 2
    done
fi
set -- -i wlan0 -s 192.168.50.0/24 -d 192.168.50.55/32 -p tcp --dport 443 --syn -j "$chain"
if ipt -C PREROUTING "$@"; then exit 0; else rc=$?; fi
[ "$rc" = 1 ] || exit "$rc"
ipt -I PREROUTING 1 "$@"
