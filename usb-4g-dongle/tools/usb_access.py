#!/usr/bin/env python3
"""Attach this identified Linux gadget to the Linux host's isolated USB namespace.

Requires root, iproute2, iptables, NetworkManager and Python 3 on the Linux host.
It never activates Ethernet or changes the host's routes or resolver.
"""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time

NAMESPACE = 'lab-ufi-inspect'
PROTECTION = Path('/run/NetworkManager/conf.d/90-lab-temporary-no-ethernet.conf')
PROTECTION_TEXT = '# Temporary Ethernet pause requested by the user. Cleared by reboot.\n[device-lab-temporary-no-ethernet]\nmatch-device=type:ethernet\nmanaged=0\n'


def identify_interface(sysroot, port, mac):
    device = sysroot / 'bus/usb/devices' / port
    if not device.exists():
        return None
    identity = tuple((device / name).read_text().strip() for name in ('idVendor', 'idProduct'))
    if identity != ('1d6b', '0104'):
        raise ValueError('The selected USB port contains a different device.')
    for link in (sysroot / 'class/net').iterdir():
        if device.resolve() not in (link / 'device').resolve().parents:
            continue
        if (link / 'address').read_text().strip().lower() != mac.lower():
            raise ValueError('The gadget network address does not match.')
        if not re.fullmatch(r'[a-zA-Z0-9_.-]{1,15}', link.name):
            raise ValueError('Unexpected interface name.')
        return link.name
    return None


def run(*args, check=True):
    return subprocess.run(args, check=check, capture_output=True, text=True, timeout=10)


def host_boundary():
    return {'routes': run('ip', '-j', 'route', 'show', 'default').stdout,
            'resolver': Path('/etc/resolv.conf').read_bytes()}


def verify_host_boundary(before, after):
    if before != after:
        raise RuntimeError('The host default route or resolver changed during attachment.')


def attach(name):
    run('ip', 'link', 'set', name, 'down')
    run('ip', 'link', 'set', name, 'netns', NAMESPACE)
    configure_namespace(name)


def configure_namespace(name):
    ns = ('ip', 'netns', 'exec', NAMESPACE)
    # Reapply the complete configuration even after an interrupted move.
    # Keep the link down until both address-family filters are installed.
    run('ip', '-n', NAMESPACE, 'link', 'set', name, 'down')
    for firewall in ('iptables', 'ip6tables'):
        run(*ns, firewall, '-w', '-N', 'LAB_UFI_ONLY', check=False)
        run(*ns, firewall, '-w', '-F', 'LAB_UFI_ONLY')
        run(*ns, firewall, '-w', '-A', 'LAB_UFI_ONLY', '-o', 'lo', '-j', 'ACCEPT')
        if firewall == 'iptables':
            run(*ns, firewall, '-w', '-A', 'LAB_UFI_ONLY', '-o', name, '-d', '192.168.71.1/32', '-j', 'ACCEPT')
        run(*ns, firewall, '-w', '-A', 'LAB_UFI_ONLY', '-j', 'REJECT')
        if not run(*ns, firewall, '-w', '-C', 'OUTPUT', '-j', 'LAB_UFI_ONLY', check=False).returncode:
            run(*ns, firewall, '-w', '-D', 'OUTPUT', '-j', 'LAB_UFI_ONLY')
        run(*ns, firewall, '-w', '-I', 'OUTPUT', '1', '-j', 'LAB_UFI_ONLY')
    run(*ns, 'ip6tables', '-w', '-P', 'OUTPUT', 'DROP')
    run('ip', '-n', NAMESPACE, 'link', 'set', 'lo', 'up')
    run('ip', '-n', NAMESPACE, 'address', 'replace', '192.168.71.2/24', 'dev', name)
    run('ip', '-n', NAMESPACE, 'link', 'set', name, 'up')
    run('ip', '-n', NAMESPACE, 'route', 'replace', 'default', 'via', '192.168.71.1', 'dev', name)
    verify_namespace(name)


def verify_namespace(name):
    links = json.loads(run('ip', '-j', '-n', NAMESPACE, 'address', 'show', 'dev', name).stdout)
    if len(links) != 1 or 'UP' not in links[0].get('flags', []) or not any(
            a.get('family') == 'inet' and a.get('local') == '192.168.71.2' and a.get('prefixlen') == 24
            for a in links[0].get('addr_info', [])):
        raise RuntimeError('USB namespace link/address readback failed.')
    routes = json.loads(run('ip', '-j', '-n', NAMESPACE, 'route', 'show', 'default').stdout)
    if not any(r.get('gateway') == '192.168.71.1' and r.get('dev') == name for r in routes):
        raise RuntimeError('USB namespace route readback failed.')
    ns = ('ip', 'netns', 'exec', NAMESPACE)
    for firewall in ('iptables', 'ip6tables'):
        output = run(*ns, firewall, '-w', '-S', 'OUTPUT').stdout.splitlines()
        rules = [line for line in output if line.startswith('-A OUTPUT ')]
        if not rules or rules[0] != '-A OUTPUT -j LAB_UFI_ONLY':
            raise RuntimeError('USB namespace firewall jump readback failed.')
        run(*ns, firewall, '-w', '-C', 'LAB_UFI_ONLY', '-o', 'lo', '-j', 'ACCEPT')
        if firewall == 'iptables':
            run(*ns, firewall, '-w', '-C', 'LAB_UFI_ONLY', '-o', name, '-d', '192.168.71.1/32', '-j', 'ACCEPT')
        run(*ns, firewall, '-w', '-C', 'LAB_UFI_ONLY', '-j', 'REJECT')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', required=True, help='Physical sysfs USB port, for example 3-1.2.4')
    parser.add_argument('--mac', required=True, help='Previously verified gadget host-interface MAC')
    parser.add_argument('--wait', type=int, default=180, help='Seconds to await re-enumeration (1–300)')
    parser.add_argument('--inspect', action='store_true', help=argparse.SUPPRESS)
    args = parser.parse_args()
    if not re.fullmatch(r'\d+-\d+(?:\.\d+)*', args.port) or not re.fullmatch(r'(?:[\da-fA-F]{2}:){5}[\da-fA-F]{2}', args.mac) or not 1 <= args.wait <= 300:
        parser.error('Invalid USB port, MAC or timeout.')
    if args.inspect:
        name = identify_interface(Path('/sys'), args.port, args.mac)
        if name:
            print(name)
            return 0
        return 1
    if os.geteuid() != 0:
        parser.error('Run with sudo. Ordinary Ethernet stays disabled.')
    before = host_boundary()
    if PROTECTION.exists() and PROTECTION.read_text() != PROTECTION_TEXT:
        raise RuntimeError('Existing Ethernet protection differs. Refusing to overwrite it.')
    if not PROTECTION.exists():
        PROTECTION.parent.mkdir(parents=True, exist_ok=True)
        PROTECTION.write_text(PROTECTION_TEXT)
        run('nmcli', 'general', 'reload')
    namespaces = [line.split()[0] for line in run('ip', 'netns', 'list').stdout.splitlines()]
    if NAMESPACE not in namespaces:
        run('ip', 'netns', 'add', NAMESPACE)
    end = time.monotonic() + args.wait
    while time.monotonic() < end:
        already = run('ip', 'netns', 'exec', NAMESPACE, sys.executable, str(Path(__file__).resolve()), '--inspect', '--port', args.port, '--mac', args.mac, check=False)
        if already.returncode == 0:
            name = already.stdout.strip()
            if not re.fullmatch(r'[a-zA-Z0-9_.-]{1,15}', name):
                raise RuntimeError('USB identity check returned an invalid interface.')
            configure_namespace(name)
            verify_host_boundary(before, host_boundary())
            print('USB isolation and addressing verified. Router 192.168.71.1; host route and resolver unchanged.')
            return 0
        name = identify_interface(Path('/sys'), args.port, args.mac)
        if name:
            attach(name)
            verify_host_boundary(before, host_boundary())
            print('USB isolated at 192.168.71.2; router 192.168.71.1. Host default route and resolver unchanged.')
            return 0
        time.sleep(.3)
    raise RuntimeError('The expected USB network gadget did not appear.')


if __name__ == '__main__':
    try:
        raise SystemExit(main())
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as error:
        # Do not dump captured subprocess output or local configuration.
        print(str(error) if isinstance(error, (ValueError, RuntimeError)) else 'USB attachment failed. Ethernet remains disabled.', file=sys.stderr)
        raise SystemExit(1)
