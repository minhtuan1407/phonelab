#!/bin/sh
# Native ARM64 service isolation test. No live bus, hardware devices, network
# interfaces, boot partition or reboot API is exposed or invoked.
set -eu
r=/srv/ufi-alpine/root
if [ "${1:-}" != isolated ]; then
    exec unshare --mount --pid --fork --net --ipc --uts --mount-proc "$0" isolated
fi
[ "$$" = 1 ]
mount --make-rprivate /
# bubblewrap requires / to be a mount point, as native pivot-root provides.
mount --bind "$r" "$r"
mount -t proc proc "$r/proc"
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs "$r/sys"
mount -t tmpfs -o mode=755,nosuid tmpfs "$r/dev"
for pair in 'null 1 3' 'zero 1 5' 'full 1 7' 'random 1 8' 'urandom 1 9' 'tty 5 0'; do
    set -- $pair
    mknod -m 666 "$r/dev/$1" c "$2" "$3"
done
mount -t tmpfs -o mode=755,nosuid,nodev tmpfs "$r/run"
mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs "$r/tmp"
ip link set lo up
mkdir -p "$r/run/openrc" "$r/run/ufi-router-reboot" "$r/run/ufi-router-control"
chmod 700 "$r/run/ufi-router-reboot"
chown 0:994 "$r/run/ufi-router-control"
chmod 750 "$r/run/ufi-router-control"
# Clone /sbin in the private tmpfs so the fixed restart queue cannot reach a
# real reboot executable. Never bind over the original busybox symlink target.
mkdir "$r/run/stage-sbin"
cp -a "$r/sbin/." "$r/run/stage-sbin/"
rm "$r/run/stage-sbin/reboot"
printf '#!/bin/sh\nprintf safe > /run/ufi-router-reboot/stage-marker\n' > "$r/run/stage-sbin/reboot"
chmod 755 "$r/run/stage-sbin/reboot"
mount --bind "$r/run/stage-sbin" "$r/sbin"
test ! -L "$r/sbin/reboot"
mkdir -p "$r/run/openrc/started"
ln -s /etc/init.d/localmount "$r/run/openrc/started/localmount"
printf 'default\n' > "$r/run/openrc/softlevel"
chroot "$r" /sbin/syslogd -n -C32 -O /dev/null > "$r/run/syslog-stage.log" 2>&1 &
logger_pid=$!
chroot "$r" /usr/sbin/sshd -t
chroot "$r" /usr/local/lib/ufi-router/helper-sandbox > "$r/run/helper-stage.log" 2>&1 &
h=$!
chroot "$r" /usr/local/lib/ufi-router/web-sandbox > "$r/run/web-stage.log" 2>&1 &
w=$!
trap 'kill "$h" "$w" "$logger_pid" 2>/dev/null || true' EXIT
ready=no
for n in $(seq 1 20); do
    if ! kill -0 "$h" 2>/dev/null || ! kill -0 "$w" 2>/dev/null; then break; fi
    if chroot "$r" /usr/bin/curl --cacert /etc/ufi-router/ca.crt -fsS https://127.0.0.1:8443/ -o /dev/null 2>/dev/null; then
        ready=yes
        break
    fi
    sleep 1
done
if [ "$ready" != yes ]; then
    cat "$r/run/helper-stage.log" "$r/run/web-stage.log"
    exit 1
fi
helper_pid=
web_pid=
for process in /proc/[0-9]*; do
    [ "$(cat "$process/comm" 2>/dev/null || true)" = routerd ] || continue
    case "$(tr '\000' ' ' < "$process/cmdline")" in
        *'routerd helper '*) helper_pid=${process##*/} ;;
        *'routerd web '*) web_pid=${process##*/} ;;
    esac
done
[ -n "$helper_pid" ] && [ -n "$web_pid" ]
awk '/^(Name|Uid|Gid|CapEff|CapBnd|NoNewPrivs):/' "/proc/$helper_pid/status" "/proc/$web_pid/status"
awk '$1=="Uid:" {if ($2!=0) exit 1; u=1} $1=="Gid:" {if ($2!=994) exit 1;g=1} $1=="CapBnd:" {if ($2!="0000000000401000") exit 1;c=1} $1=="NoNewPrivs:" {if($2!=1)exit 1;n=1} END {if(!(u&&g&&c&&n))exit 1}' "/proc/$helper_pid/status"
awk '$1=="Uid:" {if ($2!=999) exit 1;u=1} $1=="CapEff:" {if($2!="0000000000000000")exit 1;c=1} $1=="CapBnd:" {if($2!="0000000000000000")exit 1;b=1} $1=="NoNewPrivs:" {if($2!=1)exit 1;n=1} END {if(!(u&&c&&b&&n))exit 1}' "/proc/$web_pid/status"
nsenter -t "$helper_pid" -m -r -- /bin/sh -eu -c '
    if touch /etc/ufi-stage-must-deny 2>/dev/null; then rm /etc/ufi-stage-must-deny; exit 1; fi
    test ! -e /.debian/etc
    touch /var/lib/ufi-router-control/stage-write-check
    rm /var/lib/ufi-router-control/stage-write-check
'
chroot "$r" /usr/bin/logger -t 'NetworkManager[stage]' 'stage-latest'
chroot "$r" /sbin/logread > "$r/run/stage-ring.txt"
grep -q 'stage-latest' "$r/run/stage-ring.txt"
[ "$(wc -c < "$r/run/stage-ring.txt")" -le 65536 ]
nsenter -t "$helper_pid" -m -r -- /bin/setpriv --regid 994 --clear-groups \
    --no-new-privs --bounding-set=-all,+net_admin,+sys_boot --inh-caps=-all --ambient-caps=-all \
    /sbin/rc-service ufi-router-reboot start > "$r/run/queue-stage.log" 2>&1
if grep -Eq 'Setting the local clock|Checking local filesystems|Remounting' "$r/run/queue-stage.log"; then
    cat "$r/run/queue-stage.log"
    exit 1
fi
for n in $(seq 1 8); do
    [ ! -e "$r/run/ufi-router-reboot/stage-marker" ] || break
    sleep 1
done
[ "$(cat "$r/run/ufi-router-reboot/stage-marker")" = safe ]
# Real OpenRC dependency parsing, without starting any runlevel or daemon.
chroot "$r" /sbin/rc-update -u
printf 'Native Alpine staged HTTPS, privileges, readonly root, private recovery, writable checkpoint, log ring and independent fake restart queue passed.\n'
