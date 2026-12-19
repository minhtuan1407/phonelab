"""Exercise Android device identity with synthetic peers, kernel tables and firewall rules."""
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import tempfile
import time
import unittest

SOURCE = Path(__file__).resolve().parents[1]
TOKEN = 'ab' * 32
USER_MAC = '02:00:00:00:00:01'
ADMIN_MAC = '02:00:00:00:00:02'
PEER = '192.168.50.53'
PHONE = '192.168.50.55'
PORT = '44474'


def connection(mark, peer=PEER, port=PORT):
    return (f'ipv4 2 tcp 6 431999 ESTABLISHED src={peer} dst={PHONE} sport={port} dport=443 '
            f'src={PHONE} dst={peer} sport=18443 dport={port} [ASSURED] mark={mark} use=2\n')


def neighbor(mac, peer=PEER):
    return f'{peer} 0x1 0x2 {mac} * wlan0\n'


IPTABLES = r'''#!/usr/bin/python3
import json, os, sys
from pathlib import Path
r = Path(os.environ["CAMERA_TEST_RULES"])
db = json.loads(r.read_text())
args = sys.argv[1:]
assert args[:4] == ["-w", "5", "-t", "mangle"]
op, chain = args[4:6]
rule = args[6:]
if op == "-N" and chain not in db["chains"]:
    db["chains"][chain] = []
elif chain not in db["chains"]:
    sys.exit(1)
elif op == "-S":
    print("-N", chain)
    for entry in db["chains"][chain]:
        print("-A", chain, *entry)
    sys.exit(0)
elif op == "-C":
    sys.exit(0 if rule in db["chains"][chain] else 1)
elif op == "-F":
    db["chains"][chain].clear()
elif op == "-A":
    db["chains"][chain].append(rule)
elif op == "-I" and rule[0] == "1":
    db["chains"][chain].insert(0, rule[1:])
else:
    sys.exit(1)
db["writes"] += 1
r.write_text(json.dumps(db))
'''


class DeviceAccessTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.state = self.root / 'state'
        self.state.mkdir()
        self.policy = self.state / 'camera-devices'
        self.policy.write_text(f'user {USER_MAC}\nadmin {ADMIN_MAC}\n')
        self.token = self.root / 'bridge.token'
        self.token.write_text(TOKEN + '\n')
        self.conn = self.root / 'conntrack'
        self.arp = self.root / 'arp'
        self.kernel()
        self.db = self.root / 'firewall.json'
        self.foreign = ['-j', 'ANDROID_OTHER']
        self.db.write_text(json.dumps({'chains': {'PREROUTING': [self.foreign]}, 'writes': 0}))
        busybox = shutil.which('busybox')
        self.assertIsNotNone(busybox, 'tests require the host BusyBox')
        self.write_executable('bb', f'''#!/bin/sh
case "$1" in
    flock) shift; exec flock "$@" ;;
    tcpsvd) shift; exec "$CAMERA_TEST_TCPSVD" "$@" ;;
esac
exec {busybox} "$@"
''')
        self.write_executable('getprop', '#!/bin/sh\nprintf "coconut\\n"\n')
        self.write_executable('iptables', IPTABLES)
        self.write_executable('tcpsvd', '''#!/usr/bin/python3
import json, os, signal, sys
from pathlib import Path
Path(os.environ["CAMERA_TEST_LISTENER"]).write_text(json.dumps([os.getpid(), sys.argv[1:]]))
signal.pause()
''')
        self.env = {**os.environ, 'PATH': str(self.root) + ':' + os.environ['PATH'],
                    'CAMERA_TEST_RULES': str(self.db), 'CAMERA_TEST_TCPSVD': str(self.root / 'tcpsvd'),
                    'CAMERA_TEST_LISTENER': str(self.root / 'listener')}
        self.access = self.root / 'access.sh'
        self.rules = self.state / 'camera-device-rules.sh'
        for source, destination in [('android-device-rules.sh', self.rules),
                                    ('android-device-access.sh', self.access)]:
            self.assertTrue((SOURCE / source).is_file(), source + ' is missing')
            contents = (SOURCE / source).read_text()
            for original, replacement in [
                ('/data/adb/vsmart-server', self.state),
                ('/data/user_de/0/net.homelab.vsmartcamera/files/bridge.token', self.token),
                ('/data/adb/magisk/busybox', self.root / 'bb'), ('/system/bin/sh', '/bin/sh'),
                ('/proc/net/nf_conntrack', self.conn), ('/proc/net/arp', self.arp),
            ]:
                contents = contents.replace(original, str(replacement))
            destination.write_text(contents)
            destination.chmod(0o700)

    def write_executable(self, name, data):
        file = self.root / name
        file.write_text(data)
        file.chmod(0o700)

    def kernel(self, mark=0x11000000, mac=USER_MAC):
        self.conn.write_text(connection(mark))
        self.arp.write_text(neighbor(mac))

    def ask(self, command=None):
        if command is None:
            command = f'TOKEN {TOKEN}\nPEER {PEER} {PORT}\n'.encode()
        result = subprocess.run([self.access, 'lookup'], input=command, capture_output=True,
                                env=self.env, timeout=6, check=True)
        self.assertFalse(result.stderr, 'verifier wrote a diagnostic')
        head, body = result.stdout.split(b'\n', 1)
        status, length = head.split(b' ')
        self.assertEqual(int(length), len(body))
        return int(status), json.loads(body)

    def test_pair_requires_live_identity_and_slot_rechecks_current_policy(self):
        def send(cmd):
            return self.ask(f'TOKEN {TOKEN}\n{cmd}\n'.encode())
        pair = f'PAIR {PEER} {PORT}'
        for n, role, mac, mark in [(1, 'user', USER_MAC, 0x10000000),
                                    (2, 'admin', ADMIN_MAC, 0x20000000)]:
            self.kernel(mark, mac)
            expected = (200, dict(role=role, slot=str(n), address=mac))
            self.assertEqual(send(pair), expected)
            self.assertEqual(send(f'SLOT {n}'), expected)
        self.kernel(0, ADMIN_MAC)
        self.assertEqual(send(pair), (200, {'role': 'none'}))
        self.kernel(0x10000000, ADMIN_MAC)
        self.assertEqual(send(pair), (200, {'role': 'none'}))
        self.assertEqual(send('PAIR 10.77.0.1 1234'), (200, {'role': 'none'}))
        self.policy.write_text(f'user {USER_MAC}\n')
        self.assertEqual(send('SLOT 2'), (200, {'role': 'none'}))
        for bad in ['SLOT 0', 'SLOT 01', 'SLOT 4', 'SLOT 1 extra', 'PAIR foo 1']:
            self.assertNotEqual(send(bad)[0], 200)

    def test_role_requires_matching_connection_and_current_neighbor_policy(self):
        self.assertEqual(self.ask(), (200, {'role': 'user'}))
        self.kernel(0xA2000042, ADMIN_MAC)
        self.assertEqual(self.ask(), (200, {'role': 'admin'}))
        self.arp.write_text(neighbor(USER_MAC))
        self.assertEqual(self.ask(), (200, {'role': 'none'}))
        self.kernel()
        self.policy.write_text(f'admin {ADMIN_MAC}\n')
        self.assertEqual(self.ask(), (200, {'role': 'none'}))

    def test_ambiguous_partial_or_unrelated_kernel_evidence_denies_autologin(self):
        base = connection(0x10000000)
        for altered in [base + base, base.replace('ESTABLISHED', 'SYN_SENT'),
                        base.replace('dport=443 ', 'dport=18443 '),
                        base.replace('sport=18443', 'sport=443'),
                        base.replace(f'dport={PORT}', 'dport=44475'),
                        base.replace(f'dst={PEER}', 'dst=192.168.50.54'),
                        base.replace('mark=268435456', 'mark=0'), base.replace('mark=268435456', 'mark=805306368'),
                        base + base.replace('sport=18443', 'sport=443')]:
            with self.subTest(row=altered):
                self.conn.write_text(altered)
                self.assertEqual(self.ask(), (200, {'role': 'none'}))
        self.conn.write_text(base)
        row = neighbor(USER_MAC)
        for altered in [row + row, row.replace('0x2', '0x0'), row.replace('wlan0', 'eth0'),
                        row.replace(PEER, '192.168.50.54'), '']:
            with self.subTest(arp=altered):
                self.arp.write_text(altered)
                self.assertEqual(self.ask(), (200, {'role': 'none'}))
        self.arp.unlink()
        self.assertEqual(self.ask(), (200, {'role': 'none'}))
        self.kernel()
        self.conn.unlink()
        self.assertEqual(self.ask(), (200, {'role': 'none'}))

    def test_router_phone_and_other_networks_never_get_roles(self):
        for peer in ['192.168.50.1', PHONE, '192.168.50.0', '192.168.50.255', '127.0.0.1', '10.0.2.2']:
            with self.subTest(peer=peer):
                self.conn.write_text(connection(0x10000000, peer))
                self.arp.write_text(neighbor(USER_MAC, peer))
                self.assertEqual(self.ask(f'TOKEN {TOKEN}\nPEER {peer} {PORT}\n'.encode()), (200, {'role': 'none'}))

    def test_wire_rejects_invalid_auth_and_malformed_or_unterminated_commands(self):
        auth = f'TOKEN {TOKEN}\n'.encode()
        peer = f'PEER {PEER} {PORT}\n'.encode()
        for wire in [b'TOKEN ' + b'x' * 64 + b'\n' + peer, auth.replace(b'TO', b'T\x00O') + peer,
                     auth + peer.replace(b'PEER ', b'PEER  '), auth + peer.replace(b'PEER', b'PE\x00ER'),
                     auth + peer[:-1], auth + peer.replace(b'\n', b'\r\n'),
                     auth + b'PEER 192.168.50.053 443\n', auth + b'PEER 192.168.50.256 1\n',
                     auth + b'PEER 192.168.50.53 65536\n', auth + b'PEER 192.168.50.53 0\n',
                     auth + b'PEER ' + b'1' * 10000 + b'\n']:
            with self.subTest(length=len(wire)):
                code, body = self.ask(wire)
                self.assertNotEqual(code, 200)
                self.assertNotIn('role', body)
        self.token.unlink()
        self.assertNotEqual(self.ask()[0], 200)

    def open_request(self, chunks):
        client, server = socket.socketpair()
        with client, server:
            client.settimeout(1.5)
            command = [self.root / 'bb', 'timeout', '-s', 'KILL', '4', self.access, 'lookup']
            process = subprocess.Popen(command, env=self.env, stdin=server, stdout=server, stderr=subprocess.PIPE)
            server.close()
            try:
                for chunk in chunks:
                    client.sendall(chunk)
                    time.sleep(0.02)
                with client.makefile('rb') as stream:
                    reply = stream.read()
                self.assertEqual(process.wait(2), 0)
                return reply
            finally:
                if process.poll() is None:
                    process.kill()
                process.communicate()

    def test_framed_reply_arrives_while_client_write_side_is_still_open(self):
        self.assertEqual(self.open_request([b'TOK', f'EN {TOKEN}\n'.encode(), f'PEER {PEER} {PORT}\n'.encode()]),
                         b'200 15\n{"role":"user"}')

    def test_reader_stops_at_the_byte_limit_without_waiting_for_a_newline(self):
        self.assertTrue(self.open_request([b'x' * 99]).startswith(b'400 '))

    def apply(self):
        proc = subprocess.run([self.rules], capture_output=True, env=self.env, timeout=5, check=True)
        self.assertEqual((proc.stdout, proc.stderr), (b'', b''))
        return json.loads(self.db.read_text())

    def test_rules_are_scoped_idempotent_and_replace_removed_or_changed_roles(self):
        db = self.apply()
        self.assertEqual(self.apply(), db)
        jumps = [rule for rule in db['chains']['PREROUTING'] if rule != self.foreign]
        self.assertEqual(len(jumps), 1)
        jump = jumps[0]
        for flag, val in [('-i', 'wlan0'), ('-s', '192.168.50.0/24'), ('-d', PHONE + '/32'),
                          ('-p', 'tcp'), ('--dport', '443')]:
            self.assertEqual(jump[jump.index(flag) + 1], val)
        self.assertIn('--syn', jump)
        chain = jump[jump.index('-j') + 1]
        marked = db['chains'][chain]
        def read_role(rule):
            self.assertEqual(rule[rule.index('-m') + 1], 'mac')
            self.assertEqual(rule[rule.index('-j') + 1], 'CONNMARK')
            return rule[rule.index('--mac-source') + 1], rule[rule.index('--set-xmark') + 1]
        self.assertEqual(dict(map(read_role, marked)), {USER_MAC: '0x10000000/0x30000000', ADMIN_MAC: '0x20000000/0x30000000'})
        self.policy.write_text(f'admin {USER_MAC}\n')
        db = self.apply()
        self.assertIn(self.foreign, db['chains']['PREROUTING'])
        self.assertEqual(dict(map(read_role, db['chains'][chain])), {USER_MAC: '0x20000000/0x30000000'})

    def test_invalid_or_missing_policy_disables_all_marks_and_verification(self):
        for bad in [f'admin {USER_MAC}', f'user {USER_MAC.upper().replace("02", "0A", 1)}',
                    'owner 02:00:00:00:00:03', 'user 00:00:00:00:00:00', 'admin 01:00:00:00:00:03',
                    'admin 02:00:00:00:00', 'user   02:00:00:00:00:03', None]:
            self.policy.write_text(f'user {USER_MAC}\n')
            self.apply()
            if bad is None:
                self.policy.unlink()
            else:
                self.policy.write_text(f'user {USER_MAC}\n{bad}\n')
            with self.subTest(invalid=bad):
                self.assertEqual(self.ask(), (200, {'role': 'none'}))
                db = self.apply()
                self.assertTrue(all(not rules for chain, rules in db['chains'].items() if chain != 'PREROUTING'))
                self.assertIn(self.foreign, db['chains']['PREROUTING'])

    def test_watcher_owns_and_reaps_loopback_listener(self):
        child = subprocess.Popen([self.access, 'watch'], env=self.env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.addCleanup(lambda: child.poll() is None and child.kill())
        record = self.root / 'listener'
        until = time.monotonic() + 3
        while not record.exists() and time.monotonic() < until:
            time.sleep(0.02)
        self.assertTrue(record.exists(), 'watch failed to start listener')
        pid, args = json.loads(record.read_text())
        self.addCleanup(lambda: Path(f'/proc/{pid}').exists() and os.kill(pid, signal.SIGKILL))
        self.assertIn('127.0.0.1', args)
        self.assertIn('18766', args)
        self.assertLessEqual(int(args[args.index('-c') + 1]), 4)
        self.assertIn('timeout', args)
        self.assertEqual(args[-1], 'lookup')
        child.terminate()
        child.wait(3)
        self.assertFalse(Path(f'/proc/{pid}').exists(), 'previous listener survived watchdog replacement')
