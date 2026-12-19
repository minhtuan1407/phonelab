#!/system/bin/sh
# Install as /data/adb/post-fs-data.d/01-vsmart-boot-cpu-cap.sh, root, mode 0700.
# This stage blocks Android. Never wait for properties, network or charging here.
[ "$(getprop ro.product.device)" = coconut ] || exit 1
B=/data/adb/magisk/busybox
gate=/data/vsmart-native/bin/boot-power.sh
if [ -x "$gate" ] && "$B" timeout 2 /system/bin/sh "$gate" mark; then
    exit 0
fi
# Keep a conservative fallback even during a partial install or a storage error.
ppm=/proc/ppm/policy
echo "0 793000" > "$ppm/hard_userlimit_max_cpu_freq"
echo "1 793000" > "$ppm/hard_userlimit_max_cpu_freq"
echo "1 0" > "$ppm/ut_fix_core_num"
