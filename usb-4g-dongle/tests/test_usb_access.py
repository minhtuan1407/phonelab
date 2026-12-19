"""USB identity and host-boundary checks use a fake sysfs, never real links."""
import tempfile
import unittest
from unittest import mock
import json
import subprocess
import sys
from pathlib import Path
from tools.usb_access import identify_interface, verify_host_boundary
from tools import usb_access


class USBAccessTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.port = self.root / 'bus/usb/devices/3-1.2.4'
        self.port.mkdir(parents=True)
        (self.port / 'idVendor').write_text('1d6b\n')
        (self.port / 'idProduct').write_text('0104\n')
        interface = self.port / '3-1.2.4:1.0'
        interface.mkdir()
        link = self.root / 'class/net/enx001122334455'
        link.mkdir(parents=True)
        (link / 'device').symlink_to(interface)
        (link / 'address').write_text('00:11:22:33:44:55\n')

    def test_identifies_only_expected_port_and_mac(self):
        self.assertEqual(identify_interface(self.root, '3-1.2.4', '00:11:22:33:44:55'), 'enx001122334455')

    def test_wrong_gadget_or_mac_is_rejected(self):
        with self.assertRaises(ValueError):
            identify_interface(self.root, '3-1.2.4', '00:11:22:33:44:66')
        (self.port / 'idVendor').write_text('05c6')
        with self.assertRaises(ValueError):
            identify_interface(self.root, '3-1.2.4', '00:11:22:33:44:55')

    def test_another_usb_port_cannot_supply_the_interface(self):
        link = self.root / 'class/net/enx001122334455/device'
        link.unlink()
        other = self.root / 'bus/usb/devices/9-9/9-9:1.0'
        other.mkdir(parents=True)
        link.symlink_to(other)
        self.assertIsNone(identify_interface(self.root, '3-1.2.4', '00:11:22:33:44:55'))

    def test_changed_host_route_or_resolver_fails_verification(self):
        before = {'routes': 'wifi', 'resolver': b'original'}
        verify_host_boundary(before, dict(before))
        for key in before:
            changed = dict(before)
            changed[key] = 'changed'
            with self.assertRaises(RuntimeError):
                verify_host_boundary(before, changed)

    def test_rerun_repairs_an_interface_left_down_after_the_move(self):
        # The OS boundary starts at the real failure point: identity is already
        # inside the namespace, but address/filter/link configuration is absent.
        name = 'enx001122334455'
        state = {'up': False, 'address': False, 'route': False, 'rules': {'iptables': [], 'ip6tables': []}, 'jump': set()}

        def runner(*args, check=True):
            output = ''
            if args == ('ip', 'netns', 'list'):
                output = 'lab-ufi-inspect\n'
            elif '--inspect' in args:
                output = name + '\n'
            elif args[:4] == ('ip', 'netns', 'exec', 'lab-ufi-inspect'):
                program, *a = args[4:]
                if program not in state['rules']:
                    raise AssertionError('Unexpected namespace operation')
                rules = state['rules'][program]
                if '-F' in a:
                    rules.clear()
                elif '-A' in a:
                    rules.append(tuple(a[a.index('-A') + 2:]))
                elif '-I' in a:
                    state['jump'].add(program)
                elif '-D' in a:
                    state['jump'].discard(program)
                elif '-C' in a:
                    chain = a[a.index('-C') + 1]
                    present = program in state['jump'] if chain == 'OUTPUT' else tuple(a[a.index('-C') + 2:]) in rules
                    if not present:
                        if check:
                            raise subprocess.CalledProcessError(1, args)
                        return subprocess.CompletedProcess(args, 1, '', '')
                elif '-S' in a:
                    output = '-P OUTPUT ACCEPT\n' + ('-A OUTPUT -j LAB_UFI_ONLY\n' if program in state['jump'] else '')
            elif args[:1] == ('ip',) and '-n' in args:
                if 'address' in args and 'replace' in args:
                    state['address'] = True
                elif 'link' in args and args[-2:] == (name, 'up'):
                    state['up'] = True
                elif 'link' in args and args[-2:] == (name, 'down'):
                    state['up'] = False
                elif 'route' in args and 'replace' in args:
                    state['route'] = True
                elif '-j' in args and 'address' in args:
                    output = json.dumps([{'ifname': name, 'flags': ['UP'] if state['up'] else [], 'addr_info': [{'family': 'inet', 'local': '192.168.71.2', 'prefixlen': 24}] if state['address'] else []}])
                elif '-j' in args and 'route' in args:
                    output = json.dumps([{'gateway': '192.168.71.1', 'dev': name}] if state['route'] else [])
            else:
                raise AssertionError('The existing interface must stay inside its namespace')
            return subprocess.CompletedProcess(args, 0, output, '')

        protection = self.root / 'nm-protection.conf'
        protection.write_text(usb_access.PROTECTION_TEXT)
        with mock.patch.object(usb_access, 'PROTECTION', protection), mock.patch.object(usb_access.os, 'geteuid', return_value=0), \
             mock.patch.object(usb_access, 'host_boundary', return_value={'unchanged': True}), \
             mock.patch.object(usb_access, 'run', side_effect=runner), \
             mock.patch.object(sys, 'argv', ['usb_access.py', '--port', '3-1.2.4', '--mac', '00:11:22:33:44:55']):
            self.assertEqual(usb_access.main(), 0)
        self.assertTrue(state['up'] and state['address'] and state['route'], 'a moved interface needs complete configuration')
        self.assertEqual(state['jump'], {'iptables', 'ip6tables'})
        self.assertIn(('-o', name, '-d', '192.168.71.1/32', '-j', 'ACCEPT'), state['rules']['iptables'])
        self.assertEqual(state['rules']['iptables'][-1], ('-j', 'REJECT'))
        self.assertEqual(state['rules']['ip6tables'], [('-o', 'lo', '-j', 'ACCEPT'), ('-j', 'REJECT')])
