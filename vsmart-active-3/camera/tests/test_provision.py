from pathlib import Path
import hashlib
import json
import os
import sys
import tempfile
import unittest
import ipaddress
from cryptography import x509
from cryptography.x509.oid import ExtensionOID
sys.path.insert(0,str(Path(__file__).resolve().parents[1]))

class ProvisionTests(unittest.TestCase):
    def test_individual_viewers_replace_shared_verifier_and_survive_renewal(self):
        from provision import prepare
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            private = prepare(root, '192.168.50.55', 'ab' * 32)
            config = private / 'web.json'
            before = json.loads(config.read_bytes())
            login = json.loads((root / 'login.json').read_bytes())
            shared = login.pop('viewer')
            login['viewers'] = [{'username': name, 'password': name + ' test only'}
                                for name in ('first', 'second')]
            (root / 'login.json').write_text(json.dumps(login))
            prepare(root, '192.168.50.55', 'ab' * 32)
            after = json.loads(config.read_bytes())
            self.assertEqual(before['passwordHash'], after['passwordHash'])
            self.assertNotIn('viewerUsername', after)
            self.assertNotIn(shared['password'], (root / 'family-login.txt').read_text())
            self.assertEqual([x['username'] for x in after['viewers']], ['first', 'second'])
            for index, actual in enumerate(after['viewers']):
                expected = hashlib.pbkdf2_hmac('sha256', login['viewers'][index]['password'].encode(),
                                               bytes.fromhex(actual['salt']), after['iterations'])
                self.assertEqual(actual['passwordHash'], expected.hex())
                self.assertNotIn('password', actual)
            prepare(root, '192.168.50.55', 'ab' * 32)
            self.assertEqual(after, json.loads(config.read_bytes()))


    def test_saved_vpn_ip_is_covered_by_the_same_ca_and_survives_renewal(self):
        from provision import prepare
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            private = prepare(root, '192.168.50.55', 'ab' * 32)
            ca = (root / 'camera-ca.crt').read_bytes()
            key = (private / 'tls.key').read_bytes()
            accounts = (root / 'login.json').read_bytes()
            original_cfg = json.loads((private / 'web.json').read_bytes())
            cfg = dict(original_cfg, vpnAddress='10.77.0.9')
            (private / 'web.json').write_text(json.dumps(cfg))

            prepare(root, '192.168.50.55', 'ab' * 32)
            leaf = (private / 'tls.crt').read_bytes()
            cert = x509.load_pem_x509_certificate(leaf)
            cert.verify_directly_issued_by(x509.load_pem_x509_certificate(ca))
            san = cert.extensions.get_extension_for_class(x509.SubjectAlternativeName).value
            self.assertEqual(set(san.get_values_for_type(x509.IPAddress)), {
                ipaddress.IPv4Address('192.168.50.55'), ipaddress.IPv4Address('10.77.0.9')})
            self.assertEqual(san.get_values_for_type(x509.DNSName), ['camera.lab.example.org'])
            self.assertEqual(json.loads((private / 'web.json').read_bytes()), cfg)

            prepare(root, '192.168.50.55', 'ab' * 32, vpn_address='10.77.0.9')
            self.assertEqual((private / 'tls.crt').read_bytes(), leaf)
            self.assertTrue((root / 'camera-ca.crt').read_bytes() == ca)
            self.assertTrue((private / 'tls.key').read_bytes() == key)
            self.assertTrue((root / 'login.json').read_bytes() == accounts)
            prepare(root, '192.168.50.55', 'ab' * 32, vpn_address='')
            self.assertEqual(json.loads((private / 'web.json').read_bytes()), original_cfg)
            cert = x509.load_pem_x509_certificate((private / 'tls.crt').read_bytes())
            san = cert.extensions.get_extension_for_class(x509.SubjectAlternativeName).value
            self.assertEqual(san.get_values_for_type(x509.IPAddress), [ipaddress.IPv4Address('192.168.50.55')])

    def test_family_login_includes_named_url_and_ip_fallback(self):
        from provision import prepare
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            private = prepare(root, '192.168.50.55', 'ab' * 32)
            access = json.loads((root / 'login.json').read_text())
            self.assertEqual(access['url'], 'https://camera.lab.example.org')
            self.assertEqual(access['viewer']['username'], 'user')
            card = (root / 'family-login.txt').read_text()
            self.assertLess(card.index('https://camera.lab.example.org/'), card.index('https://192.168.50.55/'))
            self.assertIn('Username  user\n', card)
            self.assertEqual(json.loads((private / 'web.json').read_text())['dnsName'], 'camera.lab.example.org')
            cert = x509.load_pem_x509_certificate((private / 'tls.crt').read_bytes())
            san = cert.extensions.get_extension_for_class(x509.SubjectAlternativeName).value
            self.assertEqual(san.get_values_for_type(x509.DNSName), ['camera.lab.example.org'])
            self.assertEqual(san.get_values_for_type(x509.IPAddress), [ipaddress.IPv4Address('192.168.50.55')])

    def test_upgrade_reissues_ip_only_leaf_and_keeps_existing_accounts_and_keys(self):
        from provision import prepare
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            accounts = {
                'admin': {'username': 'owner', 'password': 'admin fixture'},
                'viewer': {'username': 'family', 'password': 'viewer fixture'},
            }
            (root / 'login.json').write_text(json.dumps(accounts))
            private = prepare(root, '192.168.50.55', 'ab' * 32, dns_name='')
            original_config = json.loads((private / 'web.json').read_text())
            original_cert = (private / 'tls.crt').read_bytes()
            keys = {path: path.read_bytes() for path in
                    (root / 'ca.key', root / 'camera-ca.crt', private / 'tls.key')}

            prepare(root, '192.168.50.55', 'ab' * 32)
            cert_bytes = (private / 'tls.crt').read_bytes()
            self.assertNotEqual(cert_bytes, original_cert, 'the IP-only certificate must be replaced')
            cert = x509.load_pem_x509_certificate(cert_bytes)
            cert.verify_directly_issued_by(x509.load_pem_x509_certificate(keys[root / 'camera-ca.crt']))
            san = cert.extensions.get_extension_for_class(x509.SubjectAlternativeName).value
            self.assertEqual(san.get_values_for_type(x509.DNSName), ['camera.lab.example.org'])
            self.assertEqual(san.get_values_for_type(x509.IPAddress), [ipaddress.IPv4Address('192.168.50.55')])
            for path, original in keys.items():
                self.assertTrue(path.read_bytes() == original, 'changed ' + path.name)
            updated_config = json.loads((private / 'web.json').read_text())
            self.assertEqual(updated_config.pop('dnsName'), 'camera.lab.example.org')
            self.assertTrue(updated_config == original_config, 'account configuration changed')
            access = json.loads((root / 'login.json').read_text())
            self.assertTrue(all(access[role] == value for role, value in accounts.items()), 'account changed')
            self.assertIn('Username  family\n', (root / 'family-login.txt').read_text())

    def test_disabling_name_removes_it_from_the_leaf_and_family_card(self):
        from provision import prepare
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            prepare(root, '192.168.50.55', 'ab' * 32)
            private = prepare(root, '192.168.50.55', 'ab' * 32, dns_name='')
            cert = x509.load_pem_x509_certificate((private / 'tls.crt').read_bytes())
            san = cert.extensions.get_extension_for_class(x509.SubjectAlternativeName).value
            self.assertEqual(san.get_values_for_type(x509.DNSName), [])
            card = (root / 'family-login.txt').read_text()
            self.assertNotIn('camera.lab.example.org', card)
            self.assertIn('https://192.168.50.55/', card)
            self.assertNotIn('dnsName', json.loads((private / 'web.json').read_text()))

    def test_invalid_name_is_rejected_before_creating_private_material(self):
        from provision import prepare
        with tempfile.TemporaryDirectory() as temporary:
            for name in ('https://camera.lab.example.org', '*.camera.lab.example.org', 'camera.lab.example.org:443', 'camera.lab.example.org/',
                         '192.168.50.56', 'home..camera', 'x' * 64 + '.camera'):
                with self.subTest(name=name):
                    root = Path(temporary) / 'private'
                    with self.assertRaises(ValueError):
                        prepare(root, '192.168.50.55', 'ab' * 32, dns_name=name)
                    self.assertFalse(root.exists())

    def test_invalid_vpn_address_is_rejected_before_issuing_a_certificate(self):
        from provision import prepare
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / 'camera'
            for address in ('198.51.100.53', '127.0.0.1', '169.254.1.1', '10.77.0.9/32', '10.77.0.9:443'):
                with self.subTest(address=address), self.assertRaises(ValueError):
                    prepare(root, '192.168.50.55', 'ab' * 32, vpn_address=address)
                self.assertFalse(root.exists())

    def test_restore_preserves_credentials_and_refreshes_bridge_token(self):
        try: from provision import prepare
        except ImportError: self.fail('Camera provisioning is missing')
        with tempfile.TemporaryDirectory() as root:
            root=Path(root); private=prepare(root,'192.168.50.55','ab'*32)
            access=json.loads((root/'login.json').read_text())
            cert=(private/'tls.crt').read_bytes(); first=(private/'web.json').read_bytes()
            prepare(root,'192.168.50.55','ef'*32)
            self.assertEqual((private/'web.json').read_bytes(),first)
            self.assertEqual((private/'tls.crt').read_bytes(),cert)
            self.assertEqual((private/'bridge.token').read_text().strip(),'ef'*32)
            self.assertEqual((root/'login.json').stat().st_mode & 0o777,0o600)
            family_card = root/'family-login.txt'
            self.assertEqual(family_card.stat().st_mode & 0o777, 0o600)
            card = family_card.read_text()
            self.assertIn(access['url'], card)
            self.assertIn(access['viewer']['password'], card)
            self.assertNotIn(access['admin']['password'], card)
            cfg=json.loads(first)
            for role, prefix in [('admin',''),('viewer','viewer')]:
                salt=cfg['salt' if not prefix else 'viewerSalt']
                digest=hashlib.pbkdf2_hmac('sha256',access[role]['password'].encode(),bytes.fromhex(salt),cfg['iterations']).hex()
                self.assertEqual(digest,cfg['passwordHash' if not prefix else 'viewerPasswordHash'])
            san=x509.load_pem_x509_certificate(cert).extensions.get_extension_for_oid(ExtensionOID.SUBJECT_ALTERNATIVE_NAME)
            self.assertIn(ipaddress.ip_address('192.168.50.55'),san.value.get_values_for_type(x509.IPAddress))
            self.assertFalse((private/'ca.key').exists())
