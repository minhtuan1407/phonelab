import importlib.util
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'tools'))


class ConfigurationPreparationTests(unittest.TestCase):
    def render(self, previous):
        spec = importlib.util.spec_from_file_location('prepare_zeroclaw', ROOT / 'tools/prepare_zeroclaw.py')
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        template = '[peer_groups.telegram_home]\nchannel = "telegram.home"\nexternal_peers = []\n'
        return module.render_configuration(template, previous)

    def test_preserves_the_existing_account_grant(self):
        result = self.render('[peer_groups.telegram_home]\nexternal_peers = ["test-account", "second-account"]\n')
        self.assertEqual(tomllib.loads(result)['peer_groups']['telegram_home']['external_peers'],
                         ['test-account', 'second-account'])

    def test_does_not_copy_unrelated_credentials(self):
        result = self.render('api_key = "private-fixture-value"\n[peer_groups.telegram_home]\nexternal_peers = ["test-account"]\n')
        self.assertNotIn('private-fixture-value', result)
        self.assertNotIn('api_key', tomllib.loads(result))

    def test_rejects_a_wildcard_or_malformed_grant(self):
        for grant in ['["*"]', '[123]', '"test-account"']:
            with self.subTest(grant=grant), self.assertRaises(ValueError):
                self.render('[peer_groups.telegram_home]\nexternal_peers = ' + grant + '\n')

    def test_cli_replaces_a_permissive_output_with_a_private_file(self):
        with tempfile.TemporaryDirectory() as directory:
            previous = Path(directory) / 'previous.toml'
            output = Path(directory) / 'prepared.toml'
            previous.write_text('[peer_groups.telegram_home]\nexternal_peers = ["test-account"]\n')
            output.write_text('old output')
            output.chmod(0o644)
            result = subprocess.run([sys.executable, str(ROOT / 'tools/prepare_zeroclaw.py'),
                                     '--existing', str(previous), '--output', str(output)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(output.stat().st_mode & 0o777, 0o600)
            self.assertEqual(tomllib.loads(output.read_text())['peer_groups']['telegram_home']['external_peers'],
                             ['test-account'])
            self.assertNotIn('test-account', result.stdout)


class RoleLauncherTests(unittest.TestCase):
    def run_launcher(self, *arguments):
        return subprocess.run(['sh', str(ROOT / 'zeroclaw/zeroclaw-chat'), *arguments],
                              capture_output=True, text=True)

    def test_unknown_role_is_rejected_before_loading_credentials(self):
        result = self.run_launcher('--role', 'unknown-role')
        self.assertEqual(result.returncode, 2)
        self.assertIn('Unknown role', result.stderr)

    def test_missing_role_is_a_usage_error(self):
        result = self.run_launcher('--role')
        self.assertEqual(result.returncode, 2)
        self.assertIn('requires a role', result.stderr)

    def test_retired_specialist_roles_are_rejected(self):
        for role in ['dev-freeswitch', 'ops', 'monitor', 'oncall']:
            with self.subTest(role=role):
                result = self.run_launcher('--role', role)
                self.assertEqual(result.returncode, 2)
                self.assertIn('Unknown role', result.stderr)


class PublicTemplateTests(unittest.TestCase):
    def setUp(self):
        from prepare_zeroclaw import render_configuration

        template = (ROOT / 'zeroclaw/config.toml').read_text()
        previous = '[peer_groups.telegram_home]\nexternal_peers = ["fixture"]\n'
        self.config = tomllib.loads(render_configuration(template, previous))

    def test_retaining_a_peer_grant_does_not_enable_external_channels(self):
        self.assertFalse(self.config["mcp"]["enabled"])
        self.assertFalse(self.config["channels"]["telegram"]["home"]["enabled"])
        self.assertEqual(self.config["peer_groups"]["telegram_home"]["external_peers"], ["fixture"])

    def test_each_rendered_role_is_limited_to_reading_its_workspace(self):
        self.assertTrue(self.config["agents"])
        for name, agent in self.config["agents"].items():
            with self.subTest(role=name):
                risk = self.config["risk_profiles"][agent["risk_profile"]]
                self.assertEqual(risk["level"], "readonly")
                self.assertTrue(risk["workspace_only"])
                self.assertFalse(agent["workspace"]["unrestricted_filesystem"])
                self.assertEqual(risk["allowed_tools"], ["file_read"])
                self.assertEqual(risk["allowed_commands"], [])


class OwnerMemoryConfigurationTests(unittest.TestCase):
    def test_both_instances_keep_only_the_optional_owner_memory_server_definition(self):
        spec = importlib.util.spec_from_file_location('prepare_zeroclaw', ROOT / 'tools/prepare_zeroclaw.py')
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        template = (ROOT / 'zeroclaw/config.toml').read_text()
        for peers in ([], ['012345']):
            with self.subTest(private_telegram=bool(peers)):
                previous = '[peer_groups.telegram_home]\nexternal_peers = ' + repr(peers)
                cfg = tomllib.loads(module.render_configuration(template, previous))
                server, = cfg['mcp']['servers']
                self.assertEqual(server['name'], 'telnyx_memory')
                self.assertEqual(server['command'], '/usr/local/lib/zeroclaw/telnyx-memory')
                self.assertEqual(server['pinned_resources'], ['telnyx-memory://owner/summary'])
                self.assertEqual(cfg['mcp_bundles']['owner_memory']['servers'], ['telnyx_memory'])
                for profile in cfg['agents'].values():
                    self.assertEqual(profile['mcp_bundles'], ['owner_memory'])
                self.assertEqual(cfg['peer_groups']['telegram_home']['external_peers'], peers)
                self.assertFalse(cfg['memory']['auto_save'])
                self.assertFalse(cfg['channels']['session_persistence'])


if __name__ == '__main__':
    unittest.main()
