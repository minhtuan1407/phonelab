"""Credential rotation must preserve recovery access and private local records."""
import base64
import hashlib
import importlib
import json
from pathlib import Path
import tempfile
import unittest

try:
    password_tool = importlib.import_module('tools.change_ui_password')
except ModuleNotFoundError:
    password_tool = None

OLD = 'old example password'
NEW = 'new example password <&> é'


class Router:
    """External SSH/service boundary; the host writes and rotation are real."""
    def __init__(self):
        self.auth = {'username': 'owner', 'credential': self.hash_password(OLD)}
        self.fail_install = False
        self.fail_login = False

    def read_auth(self):
        return json.loads(json.dumps(self.auth))

    def hash_password(self, password):
        salt = b'fixture salt with 32 bytes total!'
        return {'algorithm': 'pbkdf2-sha256', 'iterations': 210000,
                'salt': base64.b64encode(salt).decode(),
                'hash': base64.b64encode(hashlib.pbkdf2_hmac(
                    'sha256', password.encode(), salt, 210000, 32)).decode()}

    def install_auth(self, auth):
        self.auth = json.loads(json.dumps(auth))
        if self.fail_install:
            self.fail_install = False
            raise OSError('restart failed after installing hash')

    def login(self, username, password):
        c = self.auth['credential']
        digest = hashlib.pbkdf2_hmac('sha256', password.encode(),
                                   base64.b64decode(c['salt']), c['iterations'], 32)
        if (self.fail_login and password == NEW) or username != self.auth['username'] or digest != base64.b64decode(c['hash']):
            raise OSError('login rejected')


class PasswordTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(password_tool, 'Private password rotation is not implemented')
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)
        (self.root / 'secrets').mkdir(mode=0o700)
        (self.root / 'cache').mkdir(mode=0o700)
        self.router = Router()
        self.access = {'web_username': 'owner', 'web_password': OLD,
                       'wifi_password': 'Wi-Fi value <&>', 'wifi_ssid': 'UFI-Debian',
                       'wifi_address': '192.168.72.1',
                       'system_passwords': {'root': 'separate root password'}}
        for name, value in [('service-access.json', self.access), ('web-auth.json', self.router.auth)]:
            p = self.root / 'secrets' / name
            p.write_text(json.dumps(value) + '\n')
            p.chmod(0o600)
        (self.root / 'cache/router-access.html').write_text('original private instructions')

    def rotate(self, password=NEW, confirmation=NEW):
        return password_tool.rotate(self.root, password, confirmation, self.router)

    def test_success_updates_hash_and_private_records_preserving_other_secrets(self):
        self.rotate()
        self.router.login('owner', NEW)
        with self.assertRaises(OSError):
            self.router.login('owner', OLD)
        access = json.loads((self.root / 'secrets/service-access.json').read_text())
        self.assertEqual(access, {**self.access, 'web_password': NEW})
        self.assertEqual(json.loads((self.root / 'secrets/web-auth.json').read_text()), self.router.auth)
        for name in ['secrets/service-access.json', 'secrets/web-auth.json', 'cache/router-access.html']:
            self.assertEqual((self.root / name).stat().st_mode & 0o777, 0o600)
        page = (self.root / 'cache/router-access.html').read_text()
        self.assertIn('new example password &lt;&amp;&gt; é', page)
        self.assertNotIn('separate root password', page)
        self.assertIn('https://192.168.72.1/', page)
        self.assertNotIn('192.168.4.1', page)

    def test_mismatched_confirmation_does_not_change_anything(self):
        before = self.router.read_auth()
        with self.assertRaises(ValueError):
            self.rotate(NEW, 'different password')
        self.assertEqual(self.router.auth, before)
        self.assertEqual(json.loads((self.root / 'secrets/service-access.json').read_text()), self.access)

    def test_length_is_measured_in_utf8_bytes_and_controls_are_rejected(self):
        for value in ['short', 'é' * 65, 'correct length\n', 'correct length\x00']:
            with self.subTest(value=repr(value)), self.assertRaises(ValueError):
                self.rotate(value, value)
        self.router.login('owner', OLD)

    def test_failed_restart_restores_remote_and_local_credentials(self):
        old_auth = self.router.read_auth()
        self.router.fail_install = True
        with self.assertRaises(password_tool.RotationError):
            self.rotate()
        self.assertEqual(self.router.auth, old_auth)
        self.router.login('owner', OLD)
        self.assertEqual(json.loads((self.root / 'secrets/service-access.json').read_text()), self.access)
        self.assertEqual((self.root / 'cache/router-access.html').read_text(), 'original private instructions')

    def test_failed_verified_login_restores_old_password(self):
        self.router.fail_login = True
        with self.assertRaises(password_tool.RotationError):
            self.rotate()
        self.router.login('owner', OLD)
        self.assertEqual(json.loads((self.root / 'secrets/service-access.json').read_text()), self.access)

    def test_stale_local_password_fails_before_modifying_the_remote(self):
        before = self.router.read_auth()
        self.router.auth['credential'] = self.router.hash_password('another current password')
        actual = self.router.read_auth()
        with self.assertRaises(password_tool.RotationError):
            self.rotate()
        self.assertEqual(self.router.auth, actual)
        self.assertNotEqual(self.router.auth, before)

    def test_local_write_failure_rolls_back_remote_and_local_files(self):
        from unittest.mock import patch
        actual_write = password_tool.private_write
        failed = False
        def fail_once(path, data):
            nonlocal failed
            if path.name == 'web-auth.json' and not failed:
                failed = True
                raise OSError('disk full')
            actual_write(path, data)
        # The remote service is real only at the external boundary; local writes
        # remain real, with one filesystem failure injected at the write boundary.
        with patch.object(password_tool, 'private_write', side_effect=fail_once):
            with self.assertRaises(password_tool.RotationError):
                self.rotate()
        self.router.login('owner', OLD)
        self.assertEqual(json.loads((self.root / 'secrets/service-access.json').read_text()), self.access)

    def test_active_measurement_starts_a_fresh_record_and_retains_the_partial_one(self):
        from unittest.mock import patch
        import contextlib
        import io
        import subprocess
        previous = self.root / 'cache/soak-20261113T170938Z/summary.json'
        previous.parent.mkdir()
        partial = {'elapsed_seconds': 30000, 'complete': False, 'failed_samples': 0}
        previous.write_text(json.dumps(partial))
        pointer = self.root / 'cache/alpine/soak-trial.json'
        pointer.parent.mkdir()
        pointer.write_text(json.dumps({'directory': 'cache/soak-20261113T170938Z'}))
        def systemctl(command, **kwargs):
            if command == ['systemctl', '--user', '--quiet', 'is-active', 'ufi-router-soak-alpine.service']:
                return subprocess.CompletedProcess(command, 0)
            self.assertEqual(command, ['systemctl', '--user', 'restart', 'ufi-router-soak-alpine.service'])
            fresh = self.root / 'cache/soak-20261114T030000Z/summary.json'
            fresh.parent.mkdir()
            fresh.write_text(json.dumps({'elapsed_seconds': 0, 'complete': False, 'failed_samples': 0}))
            return subprocess.CompletedProcess(command, 0)
        self.assertTrue(hasattr(password_tool, 'refresh_active_trial'), 'Credential changes must refresh the sampler login')
        with patch.object(password_tool.subprocess, 'run', side_effect=systemctl), contextlib.redirect_stdout(io.StringIO()):
            password_tool.refresh_active_trial(self.root)
        record = json.loads(pointer.read_text())
        self.assertEqual(record['directory'], 'cache/soak-20261114T030000Z')
        self.assertEqual(record['earliest_end_utc'], '2026-11-15T03:00:00+00:00')
        self.assertFalse(record['previous_elapsed_counted'])
        self.assertEqual(record['previous_directory'], 'cache/soak-20261113T170938Z')
        self.assertEqual(json.loads(previous.read_text()), partial)

    def test_inactive_measurement_is_not_started_by_password_change(self):
        from unittest.mock import patch
        import subprocess
        def systemctl(command, **kwargs):
            self.assertEqual(command, ['systemctl', '--user', '--quiet', 'is-active', 'ufi-router-soak-alpine.service'])
            return subprocess.CompletedProcess(command, 3)
        self.assertTrue(hasattr(password_tool, 'refresh_active_trial'), 'Credential changes must handle an inactive sampler')
        with patch.object(password_tool.subprocess, 'run', side_effect=systemctl):
            password_tool.refresh_active_trial(self.root)
        self.assertFalse((self.root / 'cache/alpine/soak-trial.json').exists())

    def test_prompt_refuses_to_fall_back_to_visible_password_input(self):
        from unittest.mock import patch
        import contextlib
        import getpass
        import io
        import warnings
        def visible_fallback(prompt):
            warnings.warn('Cannot hide input', getpass.GetPassWarning)
            return NEW
        with patch.object(password_tool, 'ROOT', self.root), \
             patch.object(password_tool.sys, 'argv', ['change_ui_password.py']), \
             patch.object(password_tool.sys.stdin, 'isatty', return_value=True), \
             patch.object(password_tool.getpass, 'getpass', side_effect=visible_fallback), \
             patch.object(password_tool, 'SSHRouter', return_value=self.router), \
             patch.object(password_tool, 'refresh_active_trial'), \
             contextlib.redirect_stderr(io.StringIO()), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(password_tool.main(), 1)
        self.router.login('owner', OLD)


if __name__ == '__main__':
    unittest.main()
