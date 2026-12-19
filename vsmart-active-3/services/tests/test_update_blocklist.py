"""Offline regressions for the managed Pi-hole feed updater."""
import importlib.util
import datetime
import hashlib
import io
import json
from pathlib import Path
import shutil
import sqlite3
import subprocess
import tempfile
import unittest
import urllib.error
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location('blocklist', Path(__file__).parents[1] / 'update_blocklist.py')
MODULE = Path(SPEC.origin)
if MODULE.exists():
    blocklist = importlib.util.module_from_spec(SPEC)
    SPEC.loader.exec_module(blocklist)
else:
    blocklist = None


class UpdaterCase(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(blocklist, "managed updater implementation is missing")


class FeedChangeTests(UpdaterCase):
    now = datetime.datetime(2026, 11, 23, 6, tzinfo=datetime.timezone.utc)

    def response(self, data, tag=None):
        response = io.BytesIO(data)
        response.status = 200
        response.headers = {'ETag': tag} if tag else {}
        return response

    def prepare(self, root):
        folder = root / 'data/pihole/vsmart-feeds'
        (folder / 'raw').mkdir(parents=True)
        text = 'old.example\n'
        digest = hashlib.sha256(text.encode()).hexdigest()
        for index, url in enumerate(blocklist.SOURCES, 1):
            (folder / 'raw' / f'{index}.txt').write_text(text)
        (folder / 'blocklist.abp').write_text('||old.example^\n')
        receipt = {'result': 'verified', 'verified_at': self.now.isoformat(),
                   'bytes': (folder / 'blocklist.abp').stat().st_size,
                   'source_sha256': dict.fromkeys(blocklist.SOURCES, digest), 'allow_sha256': None}
        (folder / 'last-result.json').write_text(json.dumps(receipt))
        cache = {url: {'sha256': digest, 'etag': '"old"'} for url in blocklist.SOURCES}
        (folder / 'source-check.json').write_text(json.dumps(cache))
        return folder

    def test_scheduled_unchanged_uses_304_and_skips_rebuild(self):
        def unchanged(request, **kwargs):
            self.assertEqual(request.get_header('If-none-match'), '"old"')
            raise urllib.error.HTTPError(request.full_url, 304, 'Not Modified', {}, io.BytesIO())
        with tempfile.TemporaryDirectory() as tmp:
            folder = self.prepare(Path(tmp))
            receipt = (folder / 'last-result.json').read_bytes()
            with patch.object(blocklist.urllib.request, 'urlopen', side_effect=unchanged) as network, \
                    patch.object(blocklist, 'parse_sources', side_effect=AssertionError('unnecessary merge')):
                self.assertIsNone(blocklist.scheduled_sources(folder, None, self.now))
            self.assertEqual(network.call_count, 5)
            self.assertEqual((folder / 'last-result.json').read_bytes(), receipt)

    def test_changed_feed_is_retried_until_verified_even_if_the_next_response_is_304(self):
        changed = blocklist.SOURCES[2]
        def request(req, **kwargs):
            if req.full_url == changed and req.get_header('If-none-match') != '"new"':
                return self.response(b'new.example\n', '"new"')
            raise urllib.error.HTTPError(req.full_url, 304, 'Not Modified', {}, io.BytesIO())
        with tempfile.TemporaryDirectory() as tmp:
            folder = self.prepare(Path(tmp))
            receipt = (folder / 'last-result.json').read_bytes()
            with patch.object(blocklist.urllib.request, 'urlopen', side_effect=request):
                for attempt in range(2):
                    texts = blocklist.scheduled_sources(folder, None, self.now)
                    self.assertEqual(texts, ['old.example\n'] * 2 + ['new.example\n'] + ['old.example\n'] * 2)
                    # A candidate may have been cached before activation failed.
                    (folder / 'raw/3.txt').write_text(texts[2])
            self.assertEqual((folder / 'last-result.json').read_bytes(), receipt)
            self.assertEqual((folder / 'blocklist.abp').read_text(), '||old.example^\n')

    def test_feeds_without_etags_are_compared_by_content_and_failures_keep_active_list(self):
        with tempfile.TemporaryDirectory() as tmp:
            folder = self.prepare(Path(tmp))
            (folder / 'source-check.json').unlink()
            with patch.object(blocklist.urllib.request, 'urlopen', side_effect=lambda *a, **kw: self.response(b'old.example\n')):
                self.assertIsNone(blocklist.scheduled_sources(folder, None, self.now))
            with patch.object(blocklist.urllib.request, 'urlopen', side_effect=TimeoutError('offline')):
                with self.assertRaises(blocklist.Refusal):
                    blocklist.scheduled_sources(folder, None, self.now)
            self.assertEqual((folder / 'blocklist.abp').read_text(), '||old.example^\n')

    def test_daily_slot_missed_while_offline_and_changed_allow_file_force_full_check(self):
        with tempfile.TemporaryDirectory() as tmp:
            folder = self.prepare(Path(tmp))
            def response(req, **kwargs):
                self.assertIsNone(req.get_header('If-none-match'))
                return self.response(b'old.example\n', '"old"')
            with patch.object(blocklist.urllib.request, 'urlopen', side_effect=response) as network:
                self.assertIsNotNone(blocklist.scheduled_sources(folder, None, self.now.replace(hour=20, minute=30)))
                self.assertIsNotNone(blocklist.scheduled_sources(folder, 'new-allow-hash', self.now))
                self.assertEqual(network.call_count, 10)


class ParserTests(UpdaterCase):
    def test_normalizes_and_subtracts_allows_across_sources(self):
        names, _ = blocklist.parse_sources([
            '0.0.0.0 WWW.ADS.Example. other.example\n||track.example^\n||sub.parent.example^',
            '@@||ads.example^\n@@||track.example^\n||parent.example^'])
        self.assertEqual(names, {'other.example', 'sub.parent.example', 'parent.example'})
        self.assertTrue(blocklist.covered('x.sub.parent.example', names))
        self.assertFalse(blocklist.covered('notparent.example', names))

    def test_cosmetic_conditional_and_url_rules_never_become_parent_blocks(self):
        names, stats = blocklist.parse_sources([
            'baidu.com##div.ad\nfoo.example#$#div\nbar.example#@#ad\n'
            '||safe.example^$client=x\n@@||keep.example^$dnstype=A\n'
            '||keep.example^\nhttps://url.example/x\n/path.example\n'
            'one.example,two.example\n||wild*.example^\n! comment\n[Adblock Plus]'])
        self.assertEqual(names, {'keep.example'})
        self.assertGreater(stats['skipped'], 0)

    def test_accepts_nonfinal_hyphen_labels_but_rejects_malformed_names(self):
        names, _ = blocklist.parse_sources([
            '-logs.example.com\nx-.example.com\n_ok.example\n'
            'foo.-com\nfoo.com-\nx..example\n' + 'a' * 64 + '.example\n'
            'bad/example\ncom\n'])
        self.assertEqual(names, {'-logs.example.com', 'x-.example.com', '_ok.example'})

    def test_single_labels_are_not_broadened_and_numeric_dns_names_are_retained(self):
        names, _ = blocklist.parse_sources(['||countly^\n||203.0.113.210^\n||0.0.0.0^'])
        self.assertEqual(names, {'203.0.113.210', '0.0.0.0'})

    def test_coverage_checks_exact_single_label_without_descending_to_it(self):
        self.assertTrue(blocklist.covered('countly', {'countly'}))
        self.assertFalse(blocklist.covered('child.countly', {'countly'}))

    def test_missing_any_source_refuses_instead_of_partial_union(self):
        def fetch(url):
            if url == 'missing':
                raise OSError('offline')
            return 'good.example'
        with self.assertRaises(blocklist.Refusal):
            blocklist.fetch_sources(['good', 'missing'], fetch)

    def test_single_pass_still_checks_each_required_feed_before_global_exceptions(self):
        with self.assertRaisesRegex(blocklist.Refusal, 'second'):
            blocklist.parse_sources(['keep.example', 'ads.example\n@@||ads.example^'],
                                    required_sources=['first', 'second'])
        names, stats = blocklist.parse_sources(['ads.example', 'keep.example\n@@||ads.example^',
                                               '@@||keep.example^'], required_sources=['first', 'second'])
        self.assertEqual(names, set())
        self.assertEqual(stats['removed'], 2)

    def test_test_domains_extract_array_values_not_object_keys_or_icons(self):
        text = '"icon.svg", const data = {"key.example": ["ads.example", "other.example"]}'
        self.assertEqual(blocklist.test_domains(text), {'ads.example', 'other.example'})


class GuardTests(UpdaterCase):
    def test_size_boundary_and_lost_coverage(self):
        blocklist.guard(80, 100, {'suite': {'a': True, 'b': False}}, {'suite': {'a': True, 'b': True}})
        with self.assertRaises(blocklist.Refusal):
            blocklist.guard(79, 100, {'suite': {'a': True}}, {'suite': {'a': True}})
        with self.assertRaises(blocklist.Refusal):
            blocklist.guard(100, 100, {'suite': {'a': True, 'b': False}}, {'suite': {'a': False, 'b': True}})

    def test_empty_suites_missing_names_and_timeouts_refuse(self):
        cases = [({}, {}), ({'suite': {}}, {'suite': {}}),
                 ({'suite': {'a': True}}, {'suite': {'a': None}}),
                 ({'suite': {'a': None}}, {'suite': {'a': True}}),
                 ({'suite': {'a': True}}, {'suite': {}})]
        for before, after in cases:
            with self.subTest(before=before, after=after), self.assertRaises(blocklist.Refusal):
                blocklist.guard(100, 100, before, after)

    def test_dns_response_classification_does_not_reward_failures(self):
        self.assertIs(blocklist.classify_dns(0, ['0.0.0.0']), True)
        self.assertIs(blocklist.classify_dns(0, ['::']), True)
        self.assertIsNone(blocklist.classify_dns(0, []))
        self.assertIsNone(blocklist.classify_dns(3, []))
        self.assertIs(blocklist.classify_dns(0, ['192.0.2.4']), False)
        self.assertIsNone(blocklist.classify_dns(2, []))
        self.assertIsNone(blocklist.classify_dns(None, []))

    def test_probe_baseline_uses_positive_aaaa_sites_without_new_descendant_requirement(self):
        def answer(server, port, name, kind, tcp):
            return None if name in ('github.com', 'vsmart-probe.doubleclick.net') else False
        with patch.object(blocklist, 'query', side_effect=answer):
            probes = blocklist.probe_snapshot('127.0.0.1', 1053)
        self.assertIs(probes[('cloudflare.com', 'AAAA', True)], False)

    def test_new_descendant_must_sink_over_udp_and_tcp_after_activation(self):
        baseline = {('google.com', 'A', False): False}
        with patch.object(blocklist, 'query', return_value=False):
            with self.assertRaises(blocklist.Refusal):
                blocklist.verify_probes(baseline, baseline, {'doubleclick.net'}, '127.0.0.1', 1053)

    def test_benchmark_cache_falls_back_only_to_valid_nonempty_suites(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'tests.json'
            path.write_text(json.dumps({'one': ['old.example']}))
            def offline(url):
                raise OSError('offline')
            self.assertEqual(blocklist.load_tests(path, {'one': ['url']}, offline), {'one': ['old.example']})
            with self.assertRaises(blocklist.Refusal):
                blocklist.load_tests(path, {'missing': ['url']}, offline)
            with self.assertRaises(blocklist.Refusal):
                blocklist.load_tests(path, {'one': ['url']}, lambda _: '[]')


class PublicationTests(UpdaterCase):
    def test_atomic_replace_preserves_prior_file_on_failure_and_mode_on_success(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'list'
            path.write_bytes(b'old'); path.chmod(0o640)
            with patch.object(blocklist.os, 'replace', side_effect=OSError('disk')):
                with self.assertRaises(OSError):
                    blocklist.atomic_write(path, b'new')
            self.assertEqual(path.read_bytes(), b'old')
            blocklist.atomic_write(path, b'new')
            self.assertEqual(path.read_bytes(), b'new')
            self.assertEqual(path.stat().st_mode & 0o777, 0o640)
            self.assertEqual([p.name for p in path.parent.iterdir()], ['list'])

    def test_dns_timeouts_retry_and_remain_indefinite(self):
        import sys
        import types
        package = types.ModuleType('dns')
        for name in ('exception', 'message', 'query', 'rdatatype'):
            setattr(package, name, types.ModuleType('dns.' + name))
        package.exception.DNSException = TimeoutError
        package.message.make_query = lambda *args: object()
        calls = []
        def timeout(*args, **kwargs):
            calls.append(1)
            raise TimeoutError('timed out')
        package.query.udp = timeout
        package.query.tcp = timeout
        with patch.dict(sys.modules, {'dns': package, **{'dns.'+n: getattr(package, n) for n in ('exception','message','query','rdatatype')}}):
            self.assertIsNone(blocklist.query('127.0.0.1', 1053, 'ads.example'))
        self.assertEqual(len(calls), 2)

    def test_database_restore_is_refused_if_container_remains_running(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp)/'vsmart-feeds/blocklist.abp'
            target.parent.mkdir();target.write_bytes(b'||old.example^\n')
            gravity = Path(tmp)/'gravity.db';gravity.write_bytes(b'original')
            class Docker:
                def backup(self, path): path.write_bytes(b'backup')
                def apply(self, count): raise RuntimeError('failed')
                def stop(self): pass
                def is_running(self): return True
                def start(self): raise AssertionError('must not start')
            with self.assertRaises(blocklist.Refusal):
                blocklist.activate(target, b'||new.example^\n', 1, Docker(), lambda: None, lambda: None)
            self.assertEqual(gravity.read_bytes(), b'original')
            self.assertEqual(target.read_bytes(), b'||old.example^\n')

    def test_lock_excludes_another_update(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'lock'
            with blocklist.update_lock(path):
                with self.assertRaises(blocklist.Refusal):
                    with blocklist.update_lock(path):
                        self.fail('second lock acquired')

    def transaction(self, failure, rebuild_failure=False):
        temp = tempfile.TemporaryDirectory(); self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        target = root / 'data/pihole/vsmart-feeds/blocklist.abp'
        target.parent.mkdir(parents=True);target.write_bytes(b'||old.example^\n')
        gravity = root / 'data/pihole/gravity.db';gravity.write_bytes(b'original-db');gravity.chmod(0o640)
        events = []
        class Docker:
            running = True
            applies = 0
            def backup(self, path):
                events.append('backup')
                path.write_bytes(gravity.read_bytes())
            def apply(self, count):
                self.applies += 1;events.append('apply')
                gravity.write_bytes(b'changed-db')
                if failure == 'activation' and self.applies == 1:
                    raise RuntimeError('activation failed')
                if rebuild_failure and self.applies > 1:
                    raise RuntimeError('rollback rebuild failed')
            def stop(self):
                events.append('stop');self.running = False
            def start(self):
                events.append('start');self.running = True
            def is_running(self):
                return self.running
            def configuration_changed(self, backup):
                return False
        docker = Docker()
        def verify():
            events.append('verify')
            if failure == 'verification':
                raise RuntimeError('verification failed')
        def restored():
            events.append('restored')
            self.assertEqual(target.read_bytes(), b'||old.example^\n')
            self.assertTrue(docker.running)
        if failure:
            with self.assertRaises(blocklist.Refusal):
                blocklist.activate(target, b'||new.example^\n', 1, docker, verify, restored)
        else:
            blocklist.activate(target, b'||new.example^\n', 1, docker, verify, restored)
        return target, gravity, events

    def test_activation_keeps_prior_list_and_full_database_backup(self):
        target, gravity, events = self.transaction(None)
        self.assertEqual(target.read_bytes(), b'||new.example^\n')
        backup = next((target.parent/'backups').glob('*/gravity.db'))
        self.assertEqual(backup.read_bytes(), b'original-db')
        self.assertEqual(next((target.parent/'backups').glob('*/blocklist.abp')).read_bytes(), b'||old.example^\n')
        self.assertEqual(events, ['backup', 'apply', 'verify'])

    def test_failed_activation_restores_file_and_rebuilds(self):
        target, _, events = self.transaction('activation')
        self.assertEqual(target.read_bytes(), b'||old.example^\n')
        self.assertEqual(events, ['backup', 'apply', 'apply', 'restored'])

    def test_failed_postcheck_rebuilds_then_restores_database_only_while_stopped(self):
        _, gravity, events = self.transaction('verification', rebuild_failure=True)
        self.assertEqual(gravity.read_bytes(), b'original-db')
        self.assertEqual(gravity.stat().st_mode & 0o777, 0o640)
        self.assertEqual(events, ['backup', 'apply', 'verify', 'apply', 'stop', 'start', 'restored'])

    def test_failed_backup_leaves_active_file_and_no_incomplete_snapshot(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp)/'vsmart-feeds/blocklist.abp'
            target.parent.mkdir();target.write_bytes(b'||old.example^\n')
            (Path(tmp)/'gravity.db').write_bytes(b'original')
            class Docker:
                def backup(self, path): raise OSError('backup failed')
            with self.assertRaises(OSError):
                blocklist.activate(target, b'||new.example^\n', 1, Docker(), lambda: None, lambda: None)
            self.assertEqual(target.read_bytes(), b'||old.example^\n')
            self.assertEqual(list((target.parent/'backups').iterdir()), [])

    def test_retention_keeps_only_two_newest_recovery_snapshots(self):
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            for name in ['20260101', '20260102', '20260103']:
                (folder/name).mkdir(); (folder/name/'gravity.db').write_bytes(b'db')
                (folder/name/'.complete').write_text('complete\n')
            blocklist.trim_backups(folder)
            self.assertEqual(sorted(p.name for p in folder.iterdir()), ['20260102', '20260103'])

    def test_build_only_has_no_docker_or_dns_dependency_and_caches_one_copy_per_feed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with patch.object(blocklist, 'fetch', return_value='||ads.example^'), \
                    patch.object(blocklist.subprocess, 'run', side_effect=AssertionError('external command')), \
                    patch.object(blocklist, 'query', side_effect=AssertionError('DNS query')):
                self.assertEqual(blocklist.main(['--stack', str(root), '--build-only']), 0)
            folder = root/'data/pihole/vsmart-feeds'
            self.assertEqual((folder/'candidate.abp').read_text(), '||ads.example^\n')
            self.assertFalse((folder/'blocklist.abp').exists())
            self.assertEqual(len(list((folder/'raw').glob('*.txt'))), 5)

    def test_docker_rejects_wrong_managed_count_after_successful_gravity(self):
        docker = blocklist.Docker('pihole', Path('/srv/homelab/data/pihole'))
        with patch.object(docker, 'run', return_value=''), patch.object(docker, 'sql', return_value='1|10|9'):
            with self.assertRaises(blocklist.Refusal):
                docker.apply(10)

    def test_docker_command_failure_is_not_an_accepted_gravity_update(self):
        docker = blocklist.Docker('pihole', Path('/srv/homelab/data/pihole'), Path('/etc/pihole'))
        with patch.object(blocklist.subprocess, 'run', side_effect=subprocess.CalledProcessError(1, ['docker'])):
            with self.assertRaises(subprocess.CalledProcessError):
                docker.apply(1)

    def test_failed_preparation_and_incomplete_folders_do_not_displace_good_snapshots(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp)/'vsmart-feeds/blocklist.abp'
            target.parent.mkdir(); target.write_bytes(b'||old.example^\n')
            backups = target.parent/'backups'
            for stamp in ['20260101', '20260102']:
                snapshot = backups/stamp; snapshot.mkdir(parents=True)
                (snapshot/'gravity.db').write_bytes(b'complete database')
                (snapshot/'.complete').write_text('complete\n')
            for _ in range(2):
                with self.assertRaises(FileNotFoundError):
                    blocklist.activate(target, b'||new.example^\n', 1, object(), lambda: None, lambda: None)
                blocklist.trim_backups(backups)
            self.assertTrue((backups/'20260101/gravity.db').exists())
            self.assertTrue((backups/'20260102/gravity.db').exists())
            self.assertEqual(sorted(p.name for p in backups.iterdir()), ['20260101', '20260102'])
            (backups/'20990101').mkdir()
            blocklist.trim_backups(backups)
            self.assertTrue((backups/'20260101/gravity.db').exists())

    def test_concurrent_ui_edit_is_preserved_when_full_database_rollback_is_considered(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp); target = root/'vsmart-feeds/blocklist.abp'
            target.parent.mkdir(); target.write_bytes(b'||old.example^\n')
            gravity = root/'gravity.db'; events = []
            with sqlite3.connect(gravity) as db:
                db.execute('CREATE TABLE domainlist(id INTEGER PRIMARY KEY,domain TEXT,type INTEGER,enabled INTEGER)')
                db.execute("INSERT INTO domainlist VALUES(1,'old.example',0,1)")
            class Docker:
                running = True
                applies = 0
                def backup(self, path):
                    with sqlite3.connect(gravity) as src, sqlite3.connect(path) as dst:
                        src.backup(dst)
                def apply(self, count):
                    self.applies += 1
                    if self.applies == 1:
                        with sqlite3.connect(gravity) as db:
                            db.execute("INSERT INTO domainlist VALUES(2,'owner-allow.example',0,1)")
                    raise RuntimeError('rebuild failed')
                def stop(self): self.running = False; events.append('stop')
                def start(self): self.running = True; events.append('start')
                def is_running(self): return self.running
                def configuration_changed(self, backup):
                    return blocklist.configuration_fingerprint(gravity) != blocklist.configuration_fingerprint(backup)
            with self.assertRaises(blocklist.Refusal):
                blocklist.activate(target, b'||new.example^\n', 1, Docker(), lambda: None, lambda: None)
            with sqlite3.connect(gravity) as db:
                self.assertEqual(db.execute("SELECT domain FROM domainlist WHERE id=2").fetchone(), ('owner-allow.example',))
            self.assertEqual(target.read_bytes(), b'||old.example^\n')
            self.assertEqual(events, ['stop', 'start'])

    def test_retained_native_block_does_not_make_candidate_preflight_fail(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp); (root/'data/pihole').mkdir(parents=True)
            (root/'data/pihole/gravity.db').write_bytes(b'db')
            baseline = {'suite': {'native-only.example': True}}
            class Docker:
                def __init__(self, *args): pass
                def backup(self, path): path.write_bytes(b'backup')
                def apply(self, count): pass
            with patch.object(blocklist, 'fetch_sources', return_value=['good.example']), \
                    patch.object(blocklist, 'load_tests', return_value={'suite': ['native-only.example']}), \
                    patch.object(blocklist, 'live_suites', return_value={'suite': ['native-only.example']}), \
                    patch.object(blocklist, 'measurements', return_value=baseline), \
                    patch.object(blocklist, 'probe_snapshot', return_value={}), \
                    patch.object(blocklist, 'Docker', Docker):
                result = blocklist.main(['--stack', str(root), '--container', 'pihole'])
            self.assertEqual(result, 0)
            self.assertEqual((root/'data/pihole/vsmart-feeds/blocklist.abp').read_text(), '||good.example^\n')


if __name__ == '__main__':
    unittest.main()
