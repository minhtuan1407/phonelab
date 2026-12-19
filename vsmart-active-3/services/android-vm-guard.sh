#!/system/bin/sh
# Install as /data/adb/service.d/25-vsmart-vm-guard.sh. No credentials required.
set -eu
umask 077

vm_mode=${1:-boot}
vm_private=/data/adb/vsmart-vm-guard
vm_bb=/data/adb/magisk/busybox
vm_image=/data/user/0/com.excp.podroid/files/storage.img
vm_console=/data/user/0/com.excp.podroid/files/console.log

# Only the flock parent owns locks. BusyBox timeout forks a timer process;
# neither that timer nor a command descendant may inherit our lock files.
for vm_fd_path in /proc/$$/fd/*; do
    vm_fd_target=$("$vm_bb" readlink "$vm_fd_path" 2>/dev/null) || continue
    case "$vm_fd_target" in
        "$vm_private/guard.lock"|"$vm_private/check.lock")
            vm_fd_number=${vm_fd_path##*/}
            case "$vm_fd_number" in ''|*[!0-9]*) continue ;; esac
            eval "exec ${vm_fd_number}>&-"
            ;;
    esac
done

[ "$("$vm_bb" timeout -k 1 3 getprop ro.product.device)" = coconut ] || exit 1
[ "$("$vm_bb" timeout -k 1 3 getprop ro.adb.secure)" = 1 ] || exit 1
mkdir -p "$vm_private"
chmod 700 "$vm_private"

vm_clock() {
    read -r vm_clock_value vm_clock_rest < /proc/uptime
    vm_now=${vm_clock_value%%.*}
    vm_boot=$(cat /proc/sys/kernel/random/boot_id)
    case "$vm_now" in ''|*[!0-9]*) return 1 ;; esac
    case "$vm_boot" in ''|*[!a-zA-Z0-9-]*) return 1 ;; esac
}

vm_load() {
    vm_misses=0 vm_attempts=0 vm_next=0 vm_healthy=0
    if [ -f "$vm_private/runtime" ]; then
        if read -r vm_epoch vm_saved_misses vm_saved_attempts vm_saved_next vm_saved_healthy < "$vm_private/runtime"; then
            case "$vm_saved_misses:$vm_saved_attempts:$vm_saved_next:$vm_saved_healthy" in
                *[!0-9:]*|:*|*::*|*:) ;;
                *)
                    if [ "$vm_epoch" = "$vm_boot" ]; then
                        vm_misses=$vm_saved_misses vm_attempts=$vm_saved_attempts
                        vm_next=$vm_saved_next vm_healthy=$vm_saved_healthy
                    fi
                    ;;
            esac
        fi
    fi
    vm_seen=unknown vm_pids=none
}

vm_log() {
    if [ -f "$vm_private/events.log" ] &&
       [ "$("$vm_bb" stat -c %s "$vm_private/events.log")" -ge 65000 ]; then
        "$vm_bb" tail -c 65536 "$vm_private/events.log" > "$vm_private/events.previous.tmp"
        mv -f "$vm_private/events.previous.tmp" "$vm_private/events.previous.log"
        : > "$vm_private/events.log"
    fi
    printf '%s uptime=%s %s\n' "$vm_boot" "$vm_now" "$1" >> "$vm_private/events.log"
    chmod 600 "$vm_private/events.log" "$vm_private/events.previous.log" 2>/dev/null || true
    "$vm_bb" timeout -k 1 2 log -t VsmartVmGuard "$1" 2>/dev/null || true
}

vm_save() {
    vm_result=$1
    vm_enabled=paused
    [ ! -f "$vm_private/enabled" ] || vm_enabled=enabled
    vm_previous=$(sed -n 's/^result=//p' "$vm_private/status" 2>/dev/null || true)
    printf '%s %s %s %s %s\n' "$vm_boot" "$vm_misses" "$vm_attempts" "$vm_next" "$vm_healthy" > "$vm_private/runtime.tmp"
    mv -f "$vm_private/runtime.tmp" "$vm_private/runtime"
    {
        printf 'mode=%s\nresult=%s\nboot_id=%s\nlast_check_uptime=%s\n' "$vm_enabled" "$vm_result" "$vm_boot" "$vm_now"
        printf 'vm=%s\nqemu_pids=%s\nmisses=%s\nattempts=%s\nnext_attempt_uptime=%s\n' "$vm_seen" "$vm_pids" "$vm_misses" "$vm_attempts" "$vm_next"
    } > "$vm_private/status.tmp"
    mv -f "$vm_private/status.tmp" "$vm_private/status"
    chmod 600 "$vm_private/runtime" "$vm_private/status"
    if [ "$vm_previous" != "$vm_result" ]; then
        vm_log "result=$vm_result vm=$vm_seen"
    fi
}

vm_qemu() {
    if vm_found=$("$vm_bb" timeout -k 1 3 /system/bin/pidof libqemu-system-aarch64.so 2>/dev/null); then
        case "$vm_found" in ''|*[!0-9\ ]*) return 2 ;; esac
        vm_pids=$(printf '%s' "$vm_found" | tr ' ' ',')
        return 0
    else
        vm_pid_status=$?
        [ "$vm_pid_status" -eq 1 ] || return 2
        vm_pids=none
        return 0
    fi
}

vm_hold_awake() {
    [ -w /sys/power/wake_lock ] && [ -w /sys/power/wake_unlock ] || return 1
    printf 'vsmart_vm_guard\n' > /sys/power/wake_lock || return 1
    "$vm_bb" grep -qw vsmart_vm_guard /sys/power/wake_lock
}

vm_release_awake() {
    if [ -w /sys/power/wake_unlock ]; then
        printf 'vsmart_vm_guard\n' > /sys/power/wake_unlock 2>/dev/null || true
    fi
}

vm_snapshot() {
    if [ -f "$vm_private/failure.log" ]; then
        mv -f "$vm_private/failure.log" "$vm_private/failure.previous.log"
    fi
    {
        printf 'boot_id=%s uptime=%s vm=%s attempts=%s\n' "$vm_boot" "$vm_now" "$vm_seen" "$vm_attempts"
        printf '\nPodroid process-death events:\n'
        "$vm_bb" timeout -k 1 3 logcat -b events -d -t 500 2>/dev/null |
            "$vm_bb" grep -E 'am_kill|am_proc_died|am_crash|am_anr|am_low_memory' |
            "$vm_bb" grep -F com.excp.podroid | "$vm_bb" tail -c 8192 || true
        printf '\nPrevious VM console tail:\n'
        "$vm_bb" tail -c 32768 "$vm_console" 2>/dev/null || true
    } > "$vm_private/failure.tmp"
    mv -f "$vm_private/failure.tmp" "$vm_private/failure.log"
    chmod 600 "$vm_private/failure.log" "$vm_private/failure.previous.log" 2>/dev/null || true
}

vm_check() {
    vm_clock
    vm_load
    if [ ! -f "$vm_private/enabled" ]; then
        vm_release_awake
        vm_misses=0 vm_healthy=0
        vm_save paused
        return
    fi
    if ! vm_hold_awake; then
        vm_misses=0 vm_healthy=0
        vm_save wake_lock_failed
        return
    fi
    if [ "$("$vm_bb" timeout -k 1 3 getprop sys.boot_completed)" != 1 ]; then
        vm_misses=0 vm_healthy=0
        vm_save android_booting
        return
    fi
    if ! vm_qemu; then
        vm_misses=0 vm_healthy=0
        vm_save process_probe_failed
        return
    fi
    if ! vm_reply=$("$vm_bb" timeout -k 2 10 /system/bin/content call --uri content://com.excp.podroid.control --method state 2>/dev/null); then
        vm_misses=0 vm_healthy=0
        vm_save probe_failed
        return
    fi
    case "$vm_reply" in *'
'*) vm_misses=0 vm_healthy=0; vm_save probe_failed; return ;; esac
    if ! printf '%s\n' "$vm_reply" | "$vm_bb" grep -Eq '^Result: Bundle\[\{result=ok vm=(idle|stopped|error|running|starting) backend=qemu selection=QEMU stage=[^[:space:]{}]* forwards=[^[:space:]{}]+ vc=[0-9]+ uml=[^[:space:]{}]+\}\]$'; then
        vm_misses=0 vm_healthy=0
        vm_save probe_failed
        return
    fi
    vm_seen=${vm_reply#*result=ok vm=}
    vm_seen=${vm_seen%% *}
    case "$vm_seen" in
        idle|stopped|error|running|starting) ;;
        *) vm_seen=unknown; vm_misses=0 vm_healthy=0; vm_save probe_failed; return ;;
    esac

    if [ "$vm_pids" != none ]; then
        vm_misses=0
        if [ "$vm_seen" = running ]; then
            [ "$vm_healthy" -ne 0 ] || vm_healthy=$vm_now
            if [ "$((vm_now - vm_healthy))" -ge 300 ]; then
                vm_attempts=0 vm_next=0
            fi
            vm_save running
        else
            vm_healthy=0
            vm_save live_qemu
        fi
        return
    fi
    vm_healthy=0
    case "$vm_seen" in
        starting|running) vm_misses=0; vm_save "$vm_seen"; return ;;
    esac
    [ "$vm_misses" -ge 2 ] || vm_misses=$((vm_misses + 1))
    if [ "$vm_misses" -lt 2 ]; then
        vm_save confirming
        return
    fi
    if [ "$vm_now" -lt "$vm_next" ]; then
        vm_save backoff
        return
    fi
    if [ ! -f "$vm_image" ] || [ ! -s "$vm_image" ]; then
        vm_save missing_storage
        return
    fi
    # Fence a VM started concurrently through the ordinary Podroid UI.
    if ! vm_qemu; then
        vm_misses=0; vm_save process_probe_failed; return
    fi
    if [ "$vm_pids" != none ]; then
        vm_misses=0; vm_save live_qemu; return
    fi
    vm_snapshot
    vm_attempts=$((vm_attempts + 1))
    case "$vm_attempts" in
        1) vm_delay=180 ;; 2) vm_delay=360 ;; 3) vm_delay=720 ;; *) vm_delay=900 ;;
    esac
    vm_next=$((vm_now + vm_delay))
    vm_misses=0
    # Record the throttle before launching: interruption must not cause a loop.
    vm_save restart_requested
    if ! "$vm_bb" timeout -k 2 15 /system/bin/cmd activity start --user 0 -a com.excp.podroid.action.START_VM -p com.excp.podroid >/dev/null 2>&1; then
        vm_save restart_failed
    fi
}

case "$vm_mode" in
    boot)
        "$vm_bb" setsid /system/bin/sh "$0" guard </dev/null >/dev/null 2>&1 &
        ;;
    guard)
        exec "$vm_bb" flock -n "$vm_private/guard.lock" /system/bin/sh "$0" supervise
        ;;
    supervise)
        printf '%s\n' "$$" > "$vm_private/monitor.pid"
        trap 'vm_release_awake; rm -f "$vm_private/monitor.pid"' EXIT
        trap 'exit 0' HUP INT TERM
        while :; do
            if ! /system/bin/sh "$0" check; then
                vm_clock && vm_log check_failed || true
            fi
            "$vm_bb" sleep 30 || exit 1
        done
        ;;
    check)
        exec "$vm_bb" flock -n "$vm_private/check.lock" /system/bin/sh "$0" check-deadline
        ;;
    check-deadline)
        exec "$vm_bb" timeout -k 2 40 /system/bin/sh "$0" check-locked
        ;;
    check-locked) vm_check ;;
    pause|resume)
        exec "$vm_bb" flock "$vm_private/check.lock" /system/bin/sh "$0" "$vm_mode-locked"
        ;;
    pause-locked|resume-locked)
        vm_clock
        vm_load
        vm_misses=0 vm_healthy=0
        if [ "$vm_mode" = pause-locked ]; then
            rm -f "$vm_private/enabled"
            vm_release_awake
            vm_save paused
        else
            if ! vm_hold_awake; then vm_save wake_lock_failed; exit 1; fi
            : > "$vm_private/enabled"
            chmod 600 "$vm_private/enabled"
            vm_save armed
        fi
        ;;
    status)
        if [ -f "$vm_private/status" ]; then cat "$vm_private/status"; else printf 'mode=paused\nresult=not_checked\n'; fi
        ;;
    *) exit 2 ;;
esac
