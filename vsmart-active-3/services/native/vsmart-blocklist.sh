#!/system/bin/sh
# Install as /data/adb/service.d/31-vsmart-blocklist.sh, root, mode 0700.
# Native replacement for the guest's cron job: run the Pi-hole feed updater at
# :00 and :30. --if-changed refreshes changed feeds and verifies in full once per
# Vietnam day; the updater refuses and rolls back on any regression.
R=/data/vsmart-native
B=/data/adb/magisk/busybox
while :; do
    # Do not compete with service startup or an interrupted power ramp.
    until sh "$R/bin/boot-power.sh" is-ready; do sleep 15 || exit 1; done
    sleep 30 || exit 1
    sh "$R/bin/boot-power.sh" is-ready || continue
    "$B" flock -n "$R/run/blocklist.lock" "$B" nice -n 10 "$R/bin/python3" -u "$R/bin/update_blocklist.py" \
        --stack "$R" --native-root "$R/rootfs/pihole" --port 53 --if-changed \
        > "$R/logs/blocklist-latest.log" 2>&1
    # Sleep to the next :00 or :30.
    m=$(date +%M); s=$(date +%S)
    sleep $(( (30 - ${m#0} % 30) * 60 - ${s#0} ))
done
