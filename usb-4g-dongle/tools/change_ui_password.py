#!/usr/bin/env python3
"""Change the dongle's web password using a private local terminal prompt."""
import getpass
from datetime import datetime, timedelta, timezone
import html
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
import time
import warnings

ROOT = Path(__file__).resolve().parents[1]


class RotationError(Exception):
    pass


def private_write(path, data):
    """Replace a private file atomically, including after a partial write."""
    fd, name = tempfile.mkstemp(prefix='.' + path.name + '.', dir=path.parent)
    try:
        with os.fdopen(fd, 'wb') as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(name, path)
        directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    finally:
        if os.path.exists(name):
            os.unlink(name)


def encode(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + '\n').encode()


def access_page(access):
    values = {key: html.escape(str(access[key])) for key in
              ('wifi_ssid', 'wifi_password', 'web_username', 'web_password')}
    values['wifi_address'] = html.escape(str(access.get('wifi_address', '192.168.72.1')))
    return ('''<!doctype html><meta charset="utf-8"><title>Private router access</title>
<h1>Private router access</h1>
<p>Wi-Fi: {wifi_ssid}</p><p>Wi-Fi password: {wifi_password}</p>
<p>Wi-Fi dashboard: <a href="https://{wifi_address}/">https://{wifi_address}/</a></p>
<p>Linux host dashboard: <a href="https://127.0.0.1:8449/">https://127.0.0.1:8449/</a></p>
<p>Web username: {web_username}</p><p>Web password: {web_password}</p>
<p>Trust only this installation's router-ca.crt. Keep this file private.</p>
'''.format(**values)).encode()


class SSHRouter:
    def __init__(self, root):
        self.ssh = ['ssh', '-F', str(root / 'secrets/ssh-config'),
                    '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=8', 'ufi-router']

    def run(self, command, data=None):
        # Commands are fixed. Passwords and JSON travel only through SSH stdin.
        result = subprocess.run(self.ssh + [command], input=data,
                                capture_output=True, timeout=40)
        if result.returncode:
            raise OSError('Private router command failed')
        return result.stdout

    def read_auth(self):
        return json.loads(self.run('cat /etc/ufi-router/auth.json'))

    def hash_password(self, password):
        return json.loads(self.run('/usr/local/lib/ufi-router/routerd hash-password',
                                   password.encode()))

    def install_auth(self, auth):
        script = '''set -eu
umask 077
candidate=$(mktemp /etc/ufi-router/.auth.XXXXXX)
trap 'rm -f "$candidate"' EXIT
cat >"$candidate"
chown root:ufi-router "$candidate"
chmod 640 "$candidate"
mv -f "$candidate" /etc/ufi-router/auth.json
sync
rc-service ufi-router-web restart >/dev/null 2>&1
'''
        self.run('sh -c ' + shlex.quote(script), encode(auth))

    def login(self, username, password):
        command = ("curl --noproxy '*' --fail --silent --show-error "
                   "--retry 5 --retry-connrefused --retry-delay 1 --max-time 8 "
                   "--cacert /etc/ufi-router/ca.crt -H 'Content-Type: application/json' "
                   "-H 'Origin: https://127.0.0.1' --data-binary @- "
                   "https://127.0.0.1/api/login")
        response = json.loads(self.run(command, encode({'username': username, 'password': password})))
        if not response.get('csrf_token'):
            raise OSError('New web login was not verified')


def rotate(root, password, confirmation, router):
    if password != confirmation:
        raise ValueError('Passwords do not match. Nothing changed.')
    if not 12 <= len(password.encode()) <= 128 or any(ord(c) < 32 or ord(c) == 127 for c in password):
        raise ValueError('Use 12–128 UTF-8 bytes without control characters. Nothing changed.')
    access_path = root / 'secrets/service-access.json'
    auth_path = root / 'secrets/web-auth.json'
    page_path = root / 'cache/router-access.html'
    originals = {p: p.read_bytes() if p.exists() else None
                 for p in (access_path, auth_path, page_path)}
    access = json.loads(originals[access_path])
    try:
        old_auth = router.read_auth()
        router.login(old_auth['username'], access['web_password'])
        credential = router.hash_password(password)
    except Exception:
        raise RotationError('Preflight failed. No credentials changed; check USB SSH access and the private local records.') from None
    new_auth = {'username': old_auth['username'], 'credential': credential}
    new_access = {**access, 'web_username': old_auth['username'], 'web_password': password}
    replacements = {access_path: encode(new_access), auth_path: encode(new_auth)}
    if originals[page_path] is not None:
        replacements[page_path] = access_page(new_access)
    try:
        router.install_auth(new_auth)
        for path, data in replacements.items():
            private_write(path, data)
        router.login(new_auth['username'], password)
    except BaseException:
        rollback_ok = True
        try:
            router.install_auth(old_auth)
            router.login(old_auth['username'], access['web_password'])
        except Exception:
            rollback_ok = False
        for path in replacements:
            try:
                if originals[path] is None:
                    path.unlink(missing_ok=True)
                else:
                    private_write(path, originals[path])
            except OSError:
                rollback_ok = False
        if rollback_ok:
            raise RotationError('Password change failed. Previous credentials were restored and verified.') from None
        raise RotationError('Password change failed and recovery could not be fully verified. Key-based SSH still provides recovery access.') from None


def refresh_active_trial(root):
    """The existing sampler caches its password, so start a fresh measurement."""
    unit = 'ufi-router-soak-alpine.service'
    if subprocess.run(['systemctl', '--user', '--quiet', 'is-active', unit],
                      capture_output=True, timeout=10).returncode != 0:
        return
    cache = root / 'cache'
    existing = set(cache.glob('soak-*/summary.json'))
    subprocess.run(['systemctl', '--user', 'restart', unit], check=True,
                   capture_output=True, timeout=30)
    for _ in range(20):
        created = set(cache.glob('soak-*/summary.json')) - existing
        if len(created) == 1:
            summary = created.pop()
            record = cache / 'alpine/soak-trial.json'
            old = json.loads(record.read_text()) if record.exists() else {}
            start = datetime.strptime(summary.parent.name, 'soak-%Y%m%dT%H%M%SZ').replace(tzinfo=timezone.utc)
            record.parent.mkdir(mode=0o700, exist_ok=True)
            private_write(record, encode({**old, 'directory': str(summary.parent.relative_to(root)),
                'unit': unit, 'started_utc': start.isoformat(),
                'earliest_end_utc': (start + timedelta(hours=24)).isoformat(),
                'previous_directory': old.get('directory'),
                'restart_reason': 'planned_web_password_change', 'previous_elapsed_counted': False}))
            print('The active USB measurement restarted with the new login. Its previous partial record is retained; elapsed time starts again.')
            return
        time.sleep(1)
    raise OSError('New measurement record was not found')


def main():
    if len(sys.argv) != 1 or not sys.stdin.isatty():
        print('Run this command in a local terminal without arguments. Passwords are entered only at hidden prompts.', file=sys.stderr)
        return 1
    os.umask(0o077)
    try:
        with warnings.catch_warnings():
            warnings.simplefilter('error', getpass.GetPassWarning)
            password = getpass.getpass('New UI password (12–128 UTF-8 bytes): ')
            confirmation = getpass.getpass('Confirm new UI password: ')
        rotate(ROOT, password, confirmation, SSHRouter(ROOT))
    except getpass.GetPassWarning:
        print('Cannot hide terminal input. No password was read or changed.', file=sys.stderr)
        return 1
    except (ValueError, RotationError) as error:
        print(str(error), file=sys.stderr)
        return 1
    except (OSError, KeyboardInterrupt):
        print('Password command interrupted before completion. Use key-based SSH to check access.', file=sys.stderr)
        return 1
    print('UI password changed and verified over trusted HTTPS. Existing UI sessions were signed out. No reboot was required.')
    try:
        refresh_active_trial(ROOT)
    except (OSError, ValueError, subprocess.SubprocessError):
        print('The password is updated, but the USB measurement needs operator attention. Its earlier elapsed time must not be counted as a completed new trial.', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
