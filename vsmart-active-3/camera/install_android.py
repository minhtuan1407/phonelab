#!/usr/bin/env python3
"""Install the native capture adapter and scoped phone hooks on the Vsmart."""
from pathlib import Path
import argparse
import hashlib
import json
import re
import secrets
import subprocess
import sys

ROOT = Path(__file__).resolve().parent
PACKAGE = 'net.homelab.vsmartcamera'
GUARD = '/data/adb/service.d/20-vsmart-server.sh'
SENSOR = '/data/adb/service.d/26-vsmart-camera-thermal.sh'
ACCESS = '/data/adb/service.d/27-vsmart-camera-access.sh'
DEVICE_RULES = '/data/adb/vsmart-server/camera-device-rules.sh'
DEVICE_POLICY = '/data/adb/vsmart-server/camera-devices'
PRE_CAMERA_GUARD = '2681637de1978d9099cbad49f6fcf51ef627b7de9cd1acaf508b709c4d8d0f7e'

def use(adb, *arguments, data=None, capture=False):
    result = subprocess.run([*adb,*map(str,arguments)],input=data,check=True,
                            stdout=subprocess.PIPE if capture else None,timeout=60)
    return result.stdout if capture else None

def run_root(adb, command, capture=False):
    return use(adb,'shell','-T','su','-c','sh',data=(command+'\n').encode(),capture=capture)

def read_device_policy(path):
    try:
        raw = path.read_bytes()
    except FileNotFoundError:
        if path.is_symlink():
            raise ValueError('The device-access.json link has no target') from None
        return None

    def unique_roles(pairs):
        roles = dict(pairs)
        if len(roles) != len(pairs):
            raise ValueError('Repeated role in device-access.json')
        return roles

    try:
        policy = json.loads(raw, object_pairs_hook=unique_roles)
    except (json.JSONDecodeError, UnicodeDecodeError):
        raise ValueError('Invalid JSON in device-access.json') from None
    if not isinstance(policy, dict) or set(policy) != {'user', 'admin'}:
        raise ValueError('device-access.json requires user and admin arrays')
    if not all(isinstance(devices, list) for devices in policy.values()):
        raise ValueError('Each device-access.json role must list its devices in an array')
    if len(policy['user']) + len(policy['admin']) > 128:
        raise ValueError('The verifier accepts at most 128 registered devices')

    seen = set()
    lines = []
    for role in ('user', 'admin'):
        for mac in policy[role]:
            if not isinstance(mac, str) or not re.fullmatch(r'(?:[0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}', mac):
                raise ValueError('Expected a six-octet MAC address in device-access.json')
            mac = mac.lower()
            if mac == '00:00:00:00:00:00' or int(mac[:2], 16) & 1:
                raise ValueError('Each registered device needs a nonzero unicast MAC address')
            if mac in seen:
                raise ValueError('A device can appear only once in device-access.json')
            seen.add(mac)
            lines.append(f'{role} {mac}\n')
    return ''.join(lines)

def install_device_policy(adb, policy):
    prepare = f'''set -eu
umask 077
target={DEVICE_POLICY}
test ! -L "$target"
if [ -e "$target" ]; then test -f "$target"; fi
'''
    if policy is None:
        # With no local enrollment, preserve even a concurrently installed list.
        run_root(adb, prepare + '''if [ ! -e "$target" ]; then
    (set -C; : > "$target") 2>/dev/null || test -f "$target"
fi
chmod 600 "$target"
chown 0:0 "$target"''')
        return

    # ADB sends this script through stdin to root. Only validated rows reach the here-document.
    run_root(adb, prepare + '''stage=$(mktemp "$target.XXXXXX")
trap 'rm -f "$stage"' EXIT
cat > "$stage" <<'END_CAMERA_DEVICES'
''' + policy + '''END_CAMERA_DEVICES
chmod 600 "$stage"
chown 0:0 "$stage"
mv -f "$stage" "$target"''')

def install_hook(adb,path,destination,known=None):
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    existing = run_root(adb, 'if [ -f '+destination+' ]; then sha256sum '+destination+'; fi',True).split()
    if existing and existing[0].decode()==digest:
        return False
    if known and existing and existing[0].decode() not in known:
        raise RuntimeError("Existing phone hook has local changes. Compare " + destination + " with " + str(path))
    stage='/data/local/tmp/vsmart-camera-'+secrets.token_hex(12)
    try:
        use(adb,'push',path,stage)
        run_root(adb, f"""set -eu
umask 077
test "$(sha256sum {stage} | cut -d' ' -f1)" = {digest}
cp {stage} {destination}.new
chmod 700 {destination}.new
mv -f {destination}.new {destination}""")
    finally:
        use(adb,'shell','rm','-f',stage)
    return True

def refresh_worker(adb, hook, role, lock_name, changed):
    lock = '/data/adb/vsmart-server/' + lock_name
    # Android ps truncates long commands unless explicitly asked for full width.
    # Old children can briefly retain the lock. This BusyBox supports flock -n.
    run_root(adb, f"""set -eu
hook={hook}
role={role}
lock={lock}
workers() {{ ps -Aww -o PID,NAME,ARGS | awk -v h="$hook" -v r="$role" '$2=="sh" && $(NF-1)==h && $NF==r {{print $1}}'; }}
previous=$(workers)
if [ "{int(changed)}" = 1 ]; then
    for pid in $previous; do
        line=$(tr '\\000' ' ' <"/proc/$pid/cmdline" 2>/dev/null || true)
        case "$line" in *" $hook $role ") kill "$pid";; esac
    done
elif [ -n "$previous" ]; then
    exit 0
fi
for n in $(seq 1 46); do
    for pid in $(workers); do
        case " $previous " in *" $pid "*) continue;; esac
        exit 0
    done
    /data/adb/magisk/busybox setsid /data/adb/magisk/busybox flock -n "$lock" /system/bin/sh "$hook" "$role" </dev/null >/dev/null 2>&1 &
    sleep 1
done
exit 1""")

def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--address',default='192.168.50.55')
    parser.add_argument('--adb',default=str(ROOT.parent/'cache/android-tools/platform-tools/adb'))
    parser.add_argument('--hooks-only',action='store_true',help='update phone hooks and the device policy only')
    args=parser.parse_args()
    try:
        policy = read_device_policy(ROOT.parent/'secrets/camera/device-access.json')
    except ValueError as error:
        parser.error(str(error))
    adb=[args.adb,'-s',args.address+':5555']
    if use(adb,'shell','getprop','ro.product.device',capture=True).strip()!=b'coconut':
        sys.exit('Select the Vsmart Active 3')
    if not args.hooks_only:
        use(adb,'install','-r','-g',ROOT.parent/'cache/camera-build/camera.apk')
    marker='/data/adb/vsmart-server/camera-guard.sha256'
    old_mark=run_root(adb,'if [ -f '+marker+' ]; then cat '+marker+'; fi',True).decode().strip()
    allowed={PRE_CAMERA_GUARD}
    if re.fullmatch('[0-9a-f]{64}',old_mark):
        allowed.add(old_mark)
    run_root(adb,'umask 077; mkdir -p /data/adb/vsmart-server')
    update=install_hook(adb,ROOT.parent/'services/android-startup.sh',GUARD,allowed)
    install_device_policy(adb,policy)
    install_hook(adb,ROOT/'android-device-rules.sh',DEVICE_RULES)
    install_hook(adb,ROOT/'android-web-ports.sh','/data/adb/vsmart-server/camera-ports.sh')
    changed_access=install_hook(adb,ROOT/'android-device-access.sh',ACCESS)
    changed_sensor=install_hook(adb,ROOT/'android-temperature.sh',SENSOR)
    run_root(adb,'/system/bin/sh '+GUARD+' repair')
    installed_digest = hashlib.sha256((ROOT.parent/'services/android-startup.sh').read_bytes()).hexdigest()
    refresh_worker(adb,GUARD,'guard-locked','firewall.lock',update or old_mark != installed_digest)
    refresh_worker(adb,SENSOR,'watch','camera-thermal.lock',changed_sensor)
    refresh_worker(adb,ACCESS,'watch','camera-access.lock',changed_access)
    run_root(adb,"set -eu\numask 077\nsha256sum "+GUARD+" | cut -d' ' -f1 >"+marker+".new\nmv -f "+marker+".new "+marker)
    if not args.hooks_only:
        run_root(adb,'am start-foreground-service --user 0 -n '+PACKAGE+'/.MainService')

if __name__=='__main__':
    main()
