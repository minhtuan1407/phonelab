"""Run both installed launcher paths with local fixtures and a recording child."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


SOURCE = Path(__file__).resolve().parents[1] / 'zeroclaw'
PROVIDER = 'ZEROCLAW_providers__models__custom__telnyx__'
CHANNEL = 'ZEROCLAW_channels__telegram__home__'
FIELDS = [PROVIDER + key for key in ('uri', 'model', 'api_key')] + [
    CHANNEL + 'enabled', CHANNEL + 'bot_token']
DIRECT_KEY = 'fixture.direct-account'
GATEWAY_KEY = 'ltg_sk_' + 'fixture_scoped-key-01234567'
BOT_TOKEN = '12345:fixture_telegram-token'


class ModelEnvironmentTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.config = self.root / 'etc/zeroclaw'
        self.config.mkdir(parents=True)
        (self.root / 'run').mkdir()
        self.account = self.config / 'telnyx.env'
        self.scoped = self.config / 'gateway.env'
        self.marker = self.config / 'gateway.active'
        self.bot = self.root / 'opt/.env'
        self.bot.parent.mkdir()
        self.write_private(self.account, f"export {PROVIDER}api_key='{DIRECT_KEY}'\n")
        self.write_private(self.scoped, f'{PROVIDER}api_key={GATEWAY_KEY}\n')
        self.write_private(self.bot, f'OTHER_SETTING=something\nTELEGRAM_ZEROCLAW_TOKEN="{BOT_TOKEN}"\n')
        (self.root / 'var/lib/zeroclaw/agents/telnyx/workspace').mkdir(parents=True)
        self.receipt = self.root / 'received.json'

        # Relocate only the absolute installation paths in the fixtures. Production
        # uses fixed paths, including when the caller supplies its own environment.
        for name in ('model-env.sh', 'zeroclaw-chat', 'zeroclaw-telegram.openrc'):
            script = (SOURCE / name).read_text()
            for path in ('/etc/zeroclaw', '/opt/.env', '/var/lib/zeroclaw', '/usr/local/bin/zeroclaw', '/run/zeroclaw-route.lock'):
                script = script.replace(path, str(self.root) + path)
            (self.config / name).write_text(script)
        child = self.root / 'usr/local/bin/zeroclaw'
        child.parent.mkdir(parents=True)
        child.write_text(f'#!{sys.executable}\nimport json, os\n'
                         f'with open({str(self.receipt)!r}, "x") as out:\n'
                         f'    json.dump([os.environ.get(name) for name in {FIELDS!r}], out)\n')
        child.chmod(0o700)
        # The Go supervisor has its own end-to-end test of the poller's environment.
        child.with_name('zeroclaw-private-telegram').symlink_to(child)

    @staticmethod
    def write_private(path, body):
        path.write_text(body)
        path.chmod(0o600)

    def launch(self, surface, *, wrong_owner=None, uid=0):
        self.receipt.unlink(missing_ok=True)
        env = {'PATH': os.defpath, 'TEST_UID': str(uid), 'WRONG_OWNER': str(wrong_owner or ''),
               'ENTRY': str(self.config / surface), 'TELEGRAM_ZEROCLAW_TOKEN': 'inherited-bot',
               PROVIDER + 'uri': 'https://inherited.invalid/v1', PROVIDER + 'model': 'inherited',
               PROVIDER + 'api_key': 'inherited-account', CHANNEL + 'bot_token': 'inherited-bot',
               CHANNEL + 'enabled': 'true'}
        # Simulate root for id and the owner field in stat. Type, mode, size and
        # contents all come from the real files, including in unprivileged CI.
        script = '''
            id() { printf '%s\n' "$TEST_UID"; }
            stat() {
                owner=0
                if [ "$3" = "$WRONG_OWNER" ]; then owner=65534; fi
                command stat "$1" "$(printf '%s' "$2" | sed "s/%u/$owner/g")" "$3"
            }
            eerror() { printf '%s\n' "$*" >&2; }
            . "$ENTRY" || exit 1
        '''
        if surface == 'zeroclaw-telegram.openrc':
            script += 'start_pre || exit 1\nexec "$command" $command_args\n'
        shell = [shutil.which('busybox'), 'ash'] if shutil.which('busybox') else ['sh']
        result = subprocess.run([*shell, '-xc', script], env=env, cwd=self.root,
                                capture_output=True, text=True, timeout=5)
        for secret in (DIRECT_KEY, GATEWAY_KEY, BOT_TOKEN):
            self.assertNotIn(secret, result.stdout + result.stderr)
        return result

    def check_route(self, uri, model, key):
        for surface, enabled, bot in [('zeroclaw-chat', 'false', None),
                                      ('zeroclaw-telegram.openrc', 'true', BOT_TOKEN)]:
            with self.subTest(surface=surface, model=model):
                result = self.launch(surface)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(json.loads(self.receipt.read_text()), [uri, model, key, enabled, bot])

    def check_refused(self, *surfaces, **kwargs):
        for surface in surfaces or ('zeroclaw-chat', 'zeroclaw-telegram.openrc'):
            with self.subTest(surface=surface):
                self.assertNotEqual(self.launch(surface, **kwargs).returncode, 0)
                self.assertFalse(self.receipt.exists())

    def test_staging_and_rollback_keep_both_surfaces_on_direct(self):
        direct = ('https://api.telnyx.com/v2/ai/openai', 'zai-org/GLM-5.3', DIRECT_KEY)
        self.check_route(*direct)
        self.write_private(self.marker, '')
        self.account.unlink()
        self.check_route('https://llm.telnyx.com/v1', 'GLM-5.3', GATEWAY_KEY)
        self.write_private(self.account, f'{PROVIDER}api_key={DIRECT_KEY}\n')
        self.marker.unlink()
        self.check_route(*direct)

    def test_active_route_refuses_missing_invalid_or_ambiguous_scoped_credentials(self):
        self.write_private(self.marker, '')
        self.scoped.unlink()
        self.check_refused()
        for label, value in [('account key', DIRECT_KEY), ('empty suffix', 'ltg_sk_'),
                             ('shell expression', 'ltg_sk_$(false)'),
                             ('duplicate', f'{GATEWAY_KEY}\n{PROVIDER}api_key={GATEWAY_KEY}')]:
            with self.subTest(case=label):
                self.write_private(self.scoped, f'{PROVIDER}api_key={value}\n')
                self.check_refused()

    def test_refuses_insecure_or_indirect_files(self):
        self.write_private(self.marker, '')
        for path in (self.marker, self.scoped):
            with self.subTest(path=path.name):
                self.check_refused(wrong_owner=path)
                path.chmod(0o666)
                self.check_refused()
                path.chmod(0o600)
                original = path.with_suffix('.original')
                path.rename(original)
                path.symlink_to(original)
                self.check_refused()
                path.unlink()
                original.rename(path)
        self.marker.write_text('invalid marker contents\n')
        self.check_refused()
        self.marker.unlink()
        self.marker.symlink_to(self.config / 'missing')
        self.check_refused()

    def test_private_files_are_data_and_telegram_uses_only_its_own_token(self):
        canary = self.root / 'shell-executed'
        for path in (self.account, self.bot):
            with path.open('a') as handle:
                handle.write(f'touch {canary}\n{PROVIDER}uri=https://from-file.invalid\n')
        self.check_route('https://api.telnyx.com/v2/ai/openai', 'zai-org/GLM-5.3', DIRECT_KEY)
        self.assertFalse(canary.exists())
        self.write_private(self.bot, 'OTHER_SETTING=something\n')
        self.check_refused('zeroclaw-telegram.openrc')
        self.write_private(self.bot, f'TELEGRAM_ZEROCLAW_TOKEN={BOT_TOKEN}\n')
        self.bot.chmod(0o644)
        self.check_refused('zeroclaw-telegram.openrc')

    def test_missing_or_public_direct_key_and_nonroot_chat_are_refused(self):
        self.check_refused('zeroclaw-chat', uid=1001)
        self.account.chmod(0o644)
        self.check_refused()
        self.account.unlink()
        self.check_refused()


if __name__ == '__main__':
    unittest.main()
