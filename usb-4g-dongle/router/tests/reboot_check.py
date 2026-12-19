#!/usr/bin/env python3
"""Three authorized device reboots, including durable Wi-Fi recovery.

Run on the Linux host, after the single device_check and browser checks pass.
This is a hardware acceptance test, never part of the ordinary unit suite.
"""
import argparse
import json
from pathlib import Path
import subprocess
import sys
import time
from device_check import Device, ROOT


def run(*args, check=True, timeout=210):
    return subprocess.run(args, check=check, capture_output=True, text=True, timeout=timeout, cwd=ROOT)


def ssh(command, check=True):
    return run('ssh', '-F', 'secrets/ssh-config', '-o', 'ConnectTimeout=3', 'ufi-router', command, check=check, timeout=30)


def inside(mode):
    return run('sudo', '-n', 'ip', 'netns', 'exec', 'lab-ufi-inspect', sys.executable, str(Path(__file__).resolve()), '--inside', mode)


def inner(mode):
    device = Device()
    if mode == 'inspect':
        print(json.dumps(device.sample()))
        return
    device.login()
    if mode == 'pending':
        settings = device.request('/api/settings')
        settings['wifi']['ssid'] = 'UFI-Boot-Recovery'
        op = device.request('/api/settings', settings)
    else:
        op = device.request('/api/action', {'kind': 'reboot'})
    end = time.monotonic() + 75
    while time.monotonic() < end:
        status = device.request('/api/status')
        result = next((x for x in status['operations'] if x['id'] == op['id']), {})
        if result.get('state') == 'failed':
            raise RuntimeError('The native operation failed.')
        if result.get('state') == 'completed':
            expected = 'pending_confirmation' if mode == 'pending' else 'reboot_scheduled'
            assert result['result'] == expected
            print(json.dumps({'result': expected}))
            return
        time.sleep(.25)
    raise RuntimeError('No verified operation result within the test deadline.')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port')
    parser.add_argument('--mac')
    parser.add_argument('--power-cycle', action='store_true', help='Observe one physical USB unplug/reconnect instead of requesting reboots')
    parser.add_argument('--inside', choices=('inspect', 'pending', 'reboot'), help=argparse.SUPPRESS)
    args = parser.parse_args()
    if args.inside:
        return inner(args.inside)
    if not args.port or not args.mac:
        parser.error('--port and --mac must identify the already verified USB gadget')
    baseline = json.loads(ssh('/usr/local/lib/ufi-router/routerd probe').stdout)
    assert baseline['controller_readback_verified']
    ssh('test ! -e /var/lib/ufi-router-control/pending.json')
    original = baseline['settings']
    record = {'results': [], 'complete': False}
    output = ROOT / ('cache/power-cycle-check.json' if args.power_cycle else 'cache/reboot-checks.json')
    for number in ((0,) if args.power_cycle else (1, 2, 3)):
        old_boot = ssh('cat /proc/sys/kernel/random/boot_id').stdout.strip()
        if number == 0:
            print('Physical power-cycle watcher ready. No reset command is sent.', flush=True)
            end = time.monotonic() + 3600
            while time.monotonic() < end:
                if not (Path('/sys/bus/usb/devices') / args.port).exists():
                    break
                time.sleep(.2)
            else:
                raise RuntimeError('No physical USB removal was observed.')
        elif number == 2:
            inside('pending')
            ssh('test -s /var/lib/ufi-router-control/pending.json')
            ssh('systemctl reboot')
        else:
            inside('reboot')
        if number:
            end = time.monotonic() + 40
            while time.monotonic() < end:
                try:
                    status = ssh('cat /proc/sys/kernel/random/boot_id', check=False)
                except subprocess.TimeoutExpired:
                    # A USB reset can stall an already-open proxy socket.
                    break
                if status.returncode != 0:
                    break
                assert status.stdout.strip() == old_boot
                time.sleep(1)
            else:
                raise RuntimeError('The scheduled device restart was not observed.')
        run('sudo', '-n', sys.executable, str(ROOT / 'tools/usb_access.py'), '--port', args.port, '--mac', args.mac)
        end = time.monotonic() + 180
        while time.monotonic() < end:
            try:
                new_boot = ssh('cat /proc/sys/kernel/random/boot_id').stdout.strip()
                assert new_boot and new_boot != old_boot
                sample = json.loads(inside('inspect').stdout)
                probe = json.loads(ssh('/usr/local/lib/ufi-router/routerd probe').stdout)
                assert probe['controller_readback_verified'] and probe['settings'] == original
                assert not sample['stale'] and sample['cores'] == 4
                assert sample['wifi_state'] == 'connected' and sample['wifi_mode'] == 'AP'
                assert not sample['busy']
                if number == 2:
                    assert sample['settings_state'] == 'rolled_back'
                ssh('systemctl is-active ufi-router-helper ufi-router-web ufi-management-firewall NetworkManager ModemManager >/dev/null; test ! -e /var/lib/ufi-router-control/pending.json')
                break
            except (AssertionError, ValueError, subprocess.SubprocessError):
                time.sleep(2)
        else:
            raise RuntimeError('Startup acceptance did not pass within three minutes.')
        record['results'].append({'controlled_reboot': number, 'new_boot_verified': True,
                                  'physical_usb_removal_observed': number == 0,
                                  'https_authenticated': True, 'hotspot_active': True,
                                  'retained_settings_verified': True,
                                  'unfinished_transaction_recovered': number == 2,
                                  'sample': sample})
        record['complete'] = number in (0, 3)
        output.write_text(json.dumps(record, indent=2) + '\n')
        output.chmod(0o600)
        print('Physical power cycle passed.' if number == 0 else f'Controlled reboot {number} passed.', flush=True)


if __name__ == '__main__':
    main()
