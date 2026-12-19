import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

CAMERA = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(CAMERA))
import install_android as installer


class DevicePolicyTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.source = self.root / 'device-access.json'
        self.target = self.root / 'camera-devices'
        chown = self.root / 'chown'
        chown.write_text('#!/bin/sh\n[ "$1" = 0:0 ] && [ -f "$2" ]\n')
        chown.chmod(0o700)

    def apply(self):
        self.assertTrue(hasattr(installer, 'read_device_policy'), 'Installer must read the private policy')
        policy = installer.read_device_policy(self.source)

        def local_shell(adb, command, capture=False):
            command = command.replace('/data/adb/vsmart-server/camera-devices', str(self.target))
            result = subprocess.run(['sh'], input=command, text=True, capture_output=True,
                                    env={**os.environ, 'PATH': str(self.root) + ':' + os.environ['PATH']},
                                    check=True)
            self.assertEqual(result.stdout + result.stderr, '')
            return result.stdout.encode() if capture else None

        with patch.object(installer, 'run_root', local_shell):
            installer.install_device_policy([], policy)

    def test_normalizes_roles_and_publishes_a_private_file_atomically(self):
        self.target.write_text('earlier policy\n')
        old = self.root / 'previous'
        os.link(self.target, old)
        self.source.write_text(json.dumps({'admin': ['02:00:00:00:FF:02'], 'user': ['02:00:00:00:AB:01']}))
        self.apply()
        self.assertEqual(self.target.read_text(), 'user 02:00:00:00:ab:01\nadmin 02:00:00:00:ff:02\n')
        self.assertEqual(stat.S_IMODE(self.target.stat().st_mode), 0o600)
        self.assertEqual(old.read_text(), 'earlier policy\n')

    def test_absent_source_creates_empty_first_install_and_preserves_enrollment_on_upgrade(self):
        self.apply()
        self.assertEqual(self.target.read_bytes(), b'')
        self.assertEqual(stat.S_IMODE(self.target.stat().st_mode), 0o600)
        existing = b'user 02:00:00:00:00:01\n'
        self.target.write_bytes(existing)
        self.apply()
        self.assertEqual(self.target.read_bytes(), existing)
        self.source.write_text('{"user":[],"admin":[]}')
        self.apply()
        self.assertEqual(self.target.read_bytes(), b'')

    def test_refuses_invalid_or_ambiguous_policies_without_disclosing_identifiers(self):
        self.assertTrue(hasattr(installer, 'read_device_policy'), 'Installer must validate policy inputs')
        a = '02:00:00:00:AB:01'
        many = [f'02:00:00:00:01:{i:02x}' for i in range(129)]
        for raw in [
            '{', '[]', '{"user":[]}', '{"admin":[],"user":[],"other":[]}',
            '{"admin":[],"user":[],"admin":[]}', '{"admin":[],"user":"wrong"}',
            *(json.dumps({'admin': [], 'user': [bad]}) for bad in
              [None, 1, 'not-a-mac', a + '\n', '00:00:00:00:00:00', '01:00:00:00:00:02']),
            json.dumps({'user': [a, a.lower()], 'admin': []}),
            json.dumps({'user': [a], 'admin': [a.lower()]}),
            json.dumps({'user': many, 'admin': []}),
        ]:
            with self.subTest(raw=raw[:20]):
                self.source.write_text(raw)
                with self.assertRaises(ValueError) as error:
                    installer.read_device_policy(self.source)
                self.assertNotRegex(str(error.exception), r'(?:[0-9a-fA-F]{2}:){5}')
        self.source.write_text(json.dumps({'user': many[:64], 'admin': many[64:128]}))
        self.assertEqual(len(installer.read_device_policy(self.source).splitlines()), 128)


class InstallHookTests(unittest.TestCase):
    def test_hooks_only_installs_access_worker_and_repairs_without_touching_apk(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            (root / 'services').mkdir()
            (root / 'services/android-startup.sh').write_text('guard fixture')
            actions = []

            def adb_call(adb, *args, **kwargs):
                self.assertEqual(args, ('shell', 'getprop', 'ro.product.device'))
                return b'coconut'

            def root_call(adb, command, capture=False):
                self.assertNotIn('start-foreground-service', command)
                actions.append(command)
                return b'' if capture else None

            def install(adb, source, destination, known=None):
                actions.append((source.name, destination))
                return source.name == 'android-device-access.sh'

            with patch.object(sys, 'argv', ['install_android.py', '--hooks-only']), \
                 patch.object(installer, 'ROOT', root / 'camera'), \
                 patch.object(installer, 'use', adb_call), patch.object(installer, 'run_root', root_call), \
                 patch.object(installer, 'install_hook', install), \
                 patch.object(installer, 'refresh_worker', lambda adb, *args: actions.append(args)):
                try:
                    installer.main()
                except SystemExit as e:
                    self.fail(f'Hooks-only installation exited with {e.code}')
            access = '/data/adb/service.d/27-vsmart-camera-access.sh'
            rules = '/data/adb/vsmart-server/camera-device-rules.sh'
            repair = '/system/bin/sh ' + installer.GUARD + ' repair'
            self.assertLess(actions.index(('android-device-rules.sh', rules)), actions.index(repair))
            self.assertIn(('android-device-access.sh', access), actions)
            self.assertLess(actions.index(repair), actions.index((access, 'watch', 'camera-access.lock', True)))

    def test_web_port_repair_runs_installed_device_filter_and_surfaces_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, shell in [('iptables', 'exit 0'), ('camera-device-rules.sh', 'exit 19')]:
                script = root / name
                script.write_text('#!/bin/sh\n' + shell + '\n')
                script.chmod(0o700)
            source = (CAMERA / 'android-web-ports.sh').read_text()
            source = source.replace('/data/adb/vsmart-server', str(root)).replace('/system/bin/sh', '/bin/sh')
            result = subprocess.run(['sh'], input=source, text=True,
                                    env={**os.environ, 'PATH': str(root) + ':' + os.environ['PATH']})
            self.assertEqual(result.returncode, 19)
