#!/system/bin/sh
# Magisk late-start hook for an interrupted, explicitly armed capture.
trace_dir=/data/adb/vsmart-usb-power
[ -f "$trace_dir/logs/pending" ] || exit 0
[ "$(getprop ro.product.device)" = coconut ] || exit 1
exec "$trace_dir/usb-power-trace" recover
