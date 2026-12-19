#!/usr/bin/env python3
"""Build and safely activate the ESP32's five DNS feeds in local Pi-hole.

No admin password, remote Docker daemon, custom DNS parser, or ESP32 access.
Lists, downloaded inputs and recovery snapshots belong in ignored data/.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import datetime
import fcntl
import hashlib
import http.client
import ipaddress
import json
import os
from pathlib import Path
import re
import shutil
import sqlite3
import stat
import subprocess
import tempfile
import urllib.error
import urllib.request

SOURCES = [
    'https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts',
    'https://raw.githubusercontent.com/hagezi/dns-blocklists/main/wildcard/pro-onlydomains.txt',
    'https://big.oisd.nl',
    'https://raw.githubusercontent.com/hagezi/dns-blocklists/main/wildcard/tif.medium-onlydomains.txt',
    'https://cdn.iblockads.net/iblockads.net.txt',
]
TESTS = {
    'd3ward': ['https://raw.githubusercontent.com/d3ward/toolz/master/src/data/adblock_data.json',
               'https://raw.githubusercontent.com/Turtlecute33/toolz/master/src/data/adblock_data.json'],
    'iblockads': ['https://iblockads.net/src/data.js'],
}
AGENT = 'esp32-s3-hud-blocklist/1.0'
SUBSCRIPTION = 'file:///etc/pihole/vsmart-feeds/blocklist.abp'
ABP = re.compile(r'^(@@)?\|\|([a-z0-9._-]+)\^?(\$.*)?$', re.I)


class Refusal(RuntimeError):
    """Candidate or evidence is insufficient to change the active list."""


def valid_name(name, fqdn_only=False):
    # Pi-hole FTL v6.8 permits nonfinal labels that start/end in '-'.
    if not 0 < len(name) <= 255 or not re.fullmatch(r'[a-z0-9_.-]+', name):
        return False
    labels = name.split('.')
    if (fqdn_only and len(labels) < 2) or any(not 0 < len(label) <= 63 for label in labels):
        return False
    if labels[-1].startswith('-') or labels[-1].endswith('-'):
        return False
    return True


def normalize(name):
    name = name.lower().strip().lstrip('*').lstrip('.').rstrip('.')
    return name[4:] if name.startswith('www.') else name


def parse_sources(texts, required_sources=()):
    """Merge DNS rules, then apply simple exceptions across every source.

    Parsing order follows esp32-s3-hud's MIT builder. URL, cosmetic and
    conditional rules have no DNS-only equivalent and must not block parents.
    """
    names, allow = set(), set()
    stats = {'skipped': 0, 'invalid': 0, 'allow_rules': 0, 'removed': 0}
    for index, text in enumerate(texts):
        feed_names, feed_allow = set(), set()
        for raw in text.splitlines():
            line = raw.strip()
            if not line or line.startswith(('!', '#', '/', '[', ';')):
                continue
            if not line.startswith(('||', '@@')):
                if any(mark in line for mark in ('##', '#$#', '#@#', '#?#', '#%#')):
                    stats['skipped'] += 1
                    continue
                line = line.split('#', 1)[0].strip()
            if not line:
                continue
            match = ABP.fullmatch(line)
            if match:
                if match[3]:
                    stats['skipped'] += 1
                    continue
                name = normalize(match[2])
                # A single-label ESP32 entry matches only that exact name.
                # Publishing it as ||name^ would also block its descendants.
                if valid_name(name, fqdn_only=True):
                    (feed_allow if match[1] else feed_names).add(name)
                else:
                    stats['invalid'] += 1
                continue
            if line.startswith(('||', '@@', '|')) or any(c in line for c in '^$*'):
                stats['skipped'] += 1
                continue
            parts = line.split()
            entries = parts[1:] if parts[0] in ('0.0.0.0', '127.0.0.1', '::', '::1') else parts if len(parts) == 1 else []
            for entry in entries:
                name = normalize(entry)
                if valid_name(name, fqdn_only=True):
                    feed_names.add(name)
                else:
                    stats['invalid'] += 1
        if index < len(required_sources) and feed_names.issubset(feed_allow):
            raise Refusal(f'Required source has no usable domains: {required_sources[index]}')
        names.update(feed_names)
        allow.update(feed_allow)
    stats['allow_rules'] = len(allow)
    stats['removed'] = len(names & allow)
    return names - allow, stats


def fetch(url):
    request = urllib.request.Request(url, headers={'User-Agent': AGENT})
    with urllib.request.urlopen(request, timeout=180) as response:
        return response.read().decode('utf-8', 'ignore')


def fetch_sources(sources=SOURCES, downloader=None, validate=True):
    downloader = downloader or fetch
    texts = []
    for url in sources:
        print(f'Downloading {url}', flush=True)
        try:
            text = downloader(url)
        except Exception as error:
            raise Refusal(f'A required source failed: {url}: {error}') from error
        # A 200 HTML error or an empty source must not pass as a good download.
        if validate and not parse_sources([text])[0]:
            raise Refusal(f'Required source has no usable domains: {url}')
        texts.append(text)
    return texts


def json_state(path):
    try:
        data = json.loads(path.read_text())
        return data if isinstance(data, dict) else {}
    except (FileNotFoundError, ValueError):
        return {}


def check_feed(url, previous):
    """Return the response text if downloaded and the version it represents."""
    headers = {'User-Agent': AGENT, 'Accept-Encoding': 'identity'}
    tag = previous.get('etag') if isinstance(previous, dict) else None
    if (isinstance(tag, str) and tag and '\r' not in tag and '\n' not in tag
            and re.fullmatch(r'[a-f0-9]{64}', str(previous.get('sha256')))):
        headers['If-None-Match'] = tag
    request = urllib.request.Request(url, headers=headers)
    try:
        with urllib.request.urlopen(request, timeout=180) as response:
            if response.status != 200:
                raise Refusal(f'Unexpected feed HTTP status {response.status}: {url}')
            if 'If-None-Match' in headers and response.headers.get('ETag') == tag:
                return None, previous
            text = response.read().decode('utf-8', 'ignore')
            return text, {'etag': response.headers.get('ETag'), 'sha256': hashlib.sha256(text.encode()).hexdigest()}
    except urllib.error.HTTPError as error:
        if error.code == 304 and 'If-None-Match' in headers:
            error.close()
            return None, previous
        raise


def scheduled_sources(folder, allow_digest, now):
    """Skip an intermediate poll only when it matches the last verified list."""
    receipt = json_state(folder / 'last-result.json')
    cached = json_state(folder / 'source-check.json')
    target = folder / 'blocklist.abp'
    daily = now.replace(hour=20, minute=30, second=0, microsecond=0)  # 03:30 in Vietnam
    if daily > now:
        daily -= datetime.timedelta(days=1)
    try:
        verified = datetime.datetime.fromisoformat(receipt['verified_at'])
        recent = daily <= verified <= now
    except (KeyError, TypeError, ValueError):
        recent = False
    previous = receipt.get('source_sha256')
    if not isinstance(previous, dict):
        previous = {}
    incremental = (recent and receipt.get('result') == 'verified'
                   and set(previous) == set(SOURCES) and receipt.get('allow_sha256') == allow_digest
                   and target.is_file() and target.stat().st_size == receipt.get('bytes'))
    bodies, versions = {}, {}
    for url in SOURCES:
        print(f'Checking {url}', flush=True)
        try:
            bodies[url], versions[url] = check_feed(url, cached.get(url) if incremental else None)
        except (OSError, ValueError, http.client.HTTPException) as error:
            raise Refusal(f'Could not check feed {url}: {error}') from error
    if versions != cached:
        atomic_write(folder / 'source-check.json', json.dumps(versions).encode())
    observed = {url: version['sha256'] for url, version in versions.items()}
    if incremental and observed == previous:
        print('Feed check: all five sources match the verified list.', flush=True)
        return None

    changed = [url for url in SOURCES if observed[url] != previous.get(url)]
    reason = ', '.join(changed) if changed else 'scheduled full verification'
    print(f'Checking and activating the merged list: {reason}', flush=True)

    def body(url):
        if bodies[url] is not None:
            return bodies[url]
        path = folder / 'raw' / f'{SOURCES.index(url) + 1}.txt'
        if path.is_file():
            raw = path.read_bytes()
            if hashlib.sha256(raw).hexdigest() == observed[url]:
                return raw.decode()
        # A failed build, an interrupted write, or a manual edit can leave a different cache.
        return fetch(url)

    return fetch_sources(SOURCES, body, validate=False)


def covered(name, names):
    while True:
        if name in names:
            return True
        dot = name.find('.')
        if dot < 0 or '.' not in name[dot + 1:]:
            return False
        name = name[dot + 1:]


def test_domains(text):
    start = text.find('const data')
    return {name for name in re.findall(r'"([a-z0-9-]+(?:\.[a-z0-9-]+)+)"(?=\s*[,\]])', text[max(start, 0):]) if valid_name(name)}


def load_tests(path, sources=TESTS, downloader=None):
    downloader = downloader or fetch
    try:
        saved = json.loads(path.read_text())
    except (OSError, ValueError):
        saved = {}
    result = {}
    for suite, urls in sources.items():
        try:
            names = set().union(*(test_domains(downloader(url)) for url in urls))
        except Exception:
            cached = saved.get(suite, [])
            if not isinstance(cached, list) or any(not isinstance(n, str) or not valid_name(n) for n in cached):
                raise Refusal(f'Invalid cached test suite: {suite}')
            names = set(cached)
        # An empty successful response is suspicious, not a reason to erase cache.
        if not names:
            raise Refusal(f'Empty or unavailable test suite: {suite}')
        result[suite] = sorted(names)
    atomic_write(path, (json.dumps(result, indent=2) + '\n').encode())
    return result


def classify_dns(rcode, addresses):
    """True=definite blocked, False=positive address, None=not evidence."""
    if rcode != 0 or not addresses:
        return None
    return all(a in ('0.0.0.0', '127.0.0.1', '::', '::1') for a in addresses)


def query(server, port, name, kind='A', tcp=False):
    # Lazy import keeps parser/build-only usage independent of dnspython.
    import dns.exception
    import dns.message
    import dns.query
    import dns.rdatatype
    request = dns.message.make_query(name, kind)
    for _ in range(2):
        try:
            answer = (dns.query.tcp if tcp else dns.query.udp)(request, server, port=port, timeout=3)
            if answer.flags & 0x0200:  # UDP truncation is not NODATA
                answer = dns.query.tcp(request, server, port=port, timeout=3)
            addresses = [item.address for rrset in answer.answer if rrset.rdtype == dns.rdatatype.from_text(kind) for item in rrset]
            classified = classify_dns(answer.rcode(), addresses)
            if classified is not None:
                return classified
        except (dns.exception.DNSException, OSError):
            pass
    return None


def measurements(suites, server, port):
    result = {}
    for suite, names in suites.items():
        with ThreadPoolExecutor(4) as pool:
            values = list(pool.map(lambda name: query(server, port, name), names))
        result[suite] = dict(zip(names, values))
    return result


def live_suites(suites, server, port):
    measured = measurements(suites, server, port)
    # Only a definite positive upstream answer enters the shared baseline.
    live = {suite: sorted(name for name, blocked in results.items() if blocked is False)
            for suite, results in measured.items()}
    if any(not names for names in live.values()):
        raise Refusal('No definite upstream-resolving names in a test suite')
    return live


def guard(count, previous_count, before, after):
    if not count or count < 0.8 * previous_count:
        raise Refusal(f'List shrank below 80%: {count} versus {previous_count}')
    if not before or before.keys() != after.keys():
        raise Refusal('Benchmark suites are missing')
    for suite, baseline in before.items():
        current = after[suite]
        if not baseline or baseline.keys() != current.keys():
            raise Refusal(f'Empty suite or changed benchmark names: {suite}')
        if any(value is not True and value is not False for value in [*baseline.values(), *current.values()]):
            raise Refusal(f'Indefinite DNS measurement: {suite}')
        if any(blocked and not current[name] for name, blocked in baseline.items()):
            raise Refusal(f'Lost blocked benchmark domains: {suite}')


def atomic_write(path, data):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    prior = path.stat() if path.exists() else None
    fd, temporary = tempfile.mkstemp(prefix='.' + path.name + '.', dir=path.parent)
    try:
        with os.fdopen(fd, 'wb') as stream:
            if prior:
                os.fchown(stream.fileno(), prior.st_uid, prior.st_gid)
            os.fchmod(stream.fileno(), stat.S_IMODE(prior.st_mode) if prior else 0o644)
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
        directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


@contextmanager
def update_lock(path):
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open('a') as stream:
        try:
            fcntl.flock(stream, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as error:
            raise Refusal('Another blocklist update is running') from error
        try:
            yield
        finally:
            fcntl.flock(stream, fcntl.LOCK_UN)


class Docker:
    def __init__(self, container, host_pihole, container_pihole=Path('/etc/pihole')):
        self.container = container
        self.host_pihole = host_pihole
        self.container_pihole = container_pihole

    def run(self, *args, timeout=900):
        env = {**os.environ, 'GOMAXPROCS': '1', 'DOCKER_HOST': 'unix:///var/run/docker.sock'}
        # --host overrides contexts and environment pointing at remote daemons.
        result = subprocess.run(['docker', '--host', 'unix:///var/run/docker.sock', *args],
                                env=env, check=True, text=True, capture_output=True, timeout=timeout)
        if result.stdout:
            print(result.stdout.strip(), flush=True)
        return result.stdout.strip()

    def sql(self, statement):
        return self.run('exec', self.container, 'pihole-FTL', 'sqlite3',
                        str(self.container_pihole / 'gravity.db'), statement)

    def backup(self, path):
        destination = self.container_pihole / path.relative_to(self.host_pihole)
        self.sql(".backup '" + str(destination).replace("'", "''") + "'")
        if not path.is_file() or not path.stat().st_size:
            raise Refusal('No complete gravity database backup was written')

    def apply(self, count):
        self.run('exec', self.container, 'pihole', '-g')
        address = SUBSCRIPTION.replace("'", "''")
        result = self.sql("SELECT status || '|' || number || '|' || "
                          "(SELECT COUNT(*) FROM gravity WHERE adlist_id=adlist.id) "
                          f"FROM adlist WHERE address='{address}' AND enabled=1 AND type=0;")
        fields = result.split('|')
        if len(fields) != 3 or fields[0] not in ('1', '2') or fields[1:] != [str(count), str(count)]:
            raise Refusal('Managed subscription was not loaded with the exact expected count')
        self.run('exec', self.container, 'pihole', 'reloaddns')

    def stop(self):
        self.run('stop', self.container, timeout=120)

    def start(self):
        self.run('start', self.container, timeout=120)

    def is_running(self):
        return self.run('inspect', '--format', '{{.State.Running}}', self.container) == 'true'

    def configuration_changed(self, backup):
        return configuration_fingerprint(self.host_pihole / 'gravity.db') != configuration_fingerprint(backup)


class Native(Docker):
    """Pi-hole unpacked at ROOT and supervised by svc.sh on the rooted phone.

    Same interface as Docker: commands run in the Pi-hole chroot, and stop,
    start and status go through the service launcher.
    """
    BUSYBOX = '/data/adb/magisk/busybox'
    PATH = 'PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin'

    def __init__(self, root, host_pihole, launcher):
        super().__init__(None, host_pihole)
        self.root = root
        self.launcher = launcher

    def _call(self, argv, timeout=900):
        result = subprocess.run(argv, check=True, text=True, capture_output=True, timeout=timeout)
        if result.stdout:
            print(result.stdout.strip(), flush=True)
        return result.stdout.strip()

    def exec(self, *command, timeout=900):
        return self._call([self.BUSYBOX, 'env', '-i', self.PATH, self.BUSYBOX, 'chroot', str(self.root),
                           *command], timeout=timeout)

    def sql(self, statement):
        return self.exec('pihole-FTL', 'sqlite3', str(self.container_pihole / 'gravity.db'), statement)

    def apply(self, count):
        self.exec('pihole', '-g')
        address = SUBSCRIPTION.replace("'", "''")
        result = self.sql("SELECT status || '|' || number || '|' || "
                          "(SELECT COUNT(*) FROM gravity WHERE adlist_id=adlist.id) "
                          f"FROM adlist WHERE address='{address}' AND enabled=1 AND type=0;")
        fields = result.split('|')
        if len(fields) != 3 or fields[0] not in ('1', '2') or fields[1:] != [str(count), str(count)]:
            raise Refusal('Managed subscription was not loaded with the exact expected count')
        self.exec('pihole', 'reloaddns')

    def stop(self):
        self._call(['sh', str(self.launcher), 'stop', 'pihole'], timeout=120)

    def start(self):
        self._call(['sh', str(self.launcher), 'start', 'pihole'], timeout=120)

    def is_running(self):
        return 'running' in self._call(['sh', str(self.launcher), 'status', 'pihole'])


def configuration_fingerprint(path):
    """Compare owner configuration without gravity's mutable download stats."""
    tables = ('domainlist', 'group', 'client', 'adlist', 'adlist_by_group',
              'domainlist_by_group', 'client_by_group', 'domain_audit')
    download_stats = {'date_updated', 'number', 'invalid_domains', 'abp_entries', 'status'}
    state = []
    with sqlite3.connect(Path(path).resolve().as_uri() + '?mode=ro', uri=True) as db:
        existing = {row[0] for row in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
        for table in tables:
            if table not in existing:
                continue
            columns = [row[1] for row in db.execute(f'PRAGMA table_info("{table}")')
                       if table != 'adlist' or row[1] not in download_stats]
            selected = ','.join('"' + column.replace('"', '""') + '"' for column in columns)
            rows = sorted(db.execute(f'SELECT {selected} FROM "{table}"').fetchall(), key=repr)
            state.append((table, columns, rows))
    return hashlib.sha256(repr(state).encode()).hexdigest()


def activate(target, candidate, count, docker, verify, verify_restored):
    """Keep a full backup and roll back any failed activation/postcheck."""
    old = target.read_bytes() if target.exists() else None
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime('%Y%m%dT%H%M%S.%fZ')
    backup = target.parent / 'backups' / stamp
    backup.mkdir(parents=True, mode=0o700)
    gravity = target.parent.parent / 'gravity.db'
    try:
        metadata = gravity.stat()
        if old is not None:
            atomic_write(backup / 'blocklist.abp', old)
        docker.backup(backup / 'gravity.db')
        atomic_write(backup / '.complete', b'complete\n')
    except Exception:
        shutil.rmtree(backup)
        raise
    print(f'Recovery snapshot: {backup}', flush=True)
    try:
        atomic_write(target, candidate)
        docker.apply(count)
        verify()
    except Exception as failure:
        print(f'Activation failed; restoring previous state: {failure}', flush=True)
        if old is not None:
            atomic_write(target, old)
        else:
            target.unlink(missing_ok=True)
        try:
            if old is None:
                raise Refusal('First activation has no previous managed list to rebuild')
            docker.apply(len(old.splitlines()))
            verify_restored()
        except Exception as rebuild_error:
            print(f'Rollback rebuild failed; restoring full database: {rebuild_error}', flush=True)
            docker.stop()
            if docker.is_running():
                raise Refusal('Pi-hole is still running; database restore refused') from failure
            try:
                # Stop first so API/UI writes cannot race this comparison.
                if docker.configuration_changed(backup / 'gravity.db'):
                    raise Refusal('Pi-hole configuration changed during the update; '
                                  'the old feed is restored and the current database is retained. '
                                  f'Full database rollback refused; recovery snapshot: {backup}') from failure
                atomic_write(gravity, (backup / 'gravity.db').read_bytes())
                os.chown(gravity, metadata.st_uid, metadata.st_gid)
                os.chmod(gravity, stat.S_IMODE(metadata.st_mode))
                # No SQLite process remains in the stopped container.
                for suffix in ('-wal', '-shm', '-journal'):
                    Path(str(gravity) + suffix).unlink(missing_ok=True)
            finally:
                docker.start()
            verify_restored()
        raise Refusal(f'Activation failed and previous state was restored: {failure}') from failure


def trim_backups(folder):
    if folder.exists():
        snapshots = sorted(path for path in folder.iterdir()
                           if path.is_dir() and re.fullmatch(r'[0-9TZ.]+', path.name)
                           and (path / '.complete').is_file()
                           and (path / 'gravity.db').is_file())
        for path in snapshots[:-2]:
            shutil.rmtree(path)


def probe_snapshot(server, port):
    # Small independent A/AAAA checks also exercise TCP, absent from benchmarks.
    specs = [(name, kind, tcp) for name in ('google.com', 'cloudflare.com', 'doubleclick.net')
             for kind in ('A', 'AAAA') for tcp in (False, True)]
    result = {spec: query(server, port, *spec) for spec in specs}
    if any(value is None for value in result.values()):
        raise Refusal('A/AAAA UDP/TCP invariant query was indefinite')
    return result


def verify_probes(before, after, names=None, server=None, port=None):
    for spec, value in before.items():
        name = spec[0]
        # Candidate-covered ad probes must become sink answers; previously
        # permitted useful sites must keep their behavior.
        expected = True if names is not None and 'doubleclick.net' in name and covered(name, names) else value
        if after.get(spec) is not expected:
            raise Refusal(f'DNS invariant changed unexpectedly: {spec}')
    if names is not None and covered('doubleclick.net', names):
        for kind in ('A', 'AAAA'):
            for tcp in (False, True):
                if query(server, port, 'vsmart-probe.doubleclick.net', kind, tcp) is not True:
                    raise Refusal('New descendant must return NULL over UDP/TCP and A/AAAA')


def run_update(args):
    stack = args.stack.resolve()
    folder = stack / 'data/pihole/vsmart-feeds'
    target = folder / 'blocklist.abp'
    with update_lock(folder / 'update.lock'):
        allow_text = args.allow_file.read_text() if args.allow_file else None
        allow_digest = hashlib.sha256(allow_text.encode()).hexdigest() if allow_text is not None else None
        if args.if_changed:
            texts = scheduled_sources(folder, allow_digest, datetime.datetime.now(datetime.timezone.utc))
            if texts is None:
                return 0
        else:
            texts = fetch_sources(validate=False)
        print('Merging and validating all feeds.', flush=True)
        inputs = texts if allow_text is None else [*texts, allow_text]
        names, stats = parse_sources(inputs, required_sources=SOURCES)
        source_hashes = {url: hashlib.sha256(text.encode()).hexdigest() for url, text in zip(SOURCES, texts)}
        for index, text in enumerate(texts):
            atomic_write(folder / 'raw' / f'{index + 1}.txt', text.encode())
        old = target.read_bytes() if target.exists() else b''
        previous_count = len(old.splitlines())
        if not names or len(names) < previous_count * 0.8:
            raise Refusal(f'Candidate shrank below 80%: {len(names)} versus {previous_count}')
        candidate = ''.join(f'||{name}^\n' for name in sorted(names)).encode()
        atomic_write(folder / 'candidate.abp', candidate)
        summary = {'time': datetime.datetime.now(datetime.timezone.utc).isoformat(),
                   'domains': len(names), 'bytes': len(candidate), 'sources': SOURCES, **stats}
        atomic_write(folder / 'candidate.json', (json.dumps(summary, indent=2) + '\n').encode())
        print(json.dumps(summary), flush=True)
        if args.build_only:
            print(f'Candidate prepared: {folder / "candidate.abp"}', flush=True)
            return 0
        suites = load_tests(folder / 'adblock-tests.json')
        live = live_suites(suites, args.upstream, args.upstream_port)
        baseline = measurements(live, args.resolver, args.port)
        # Baseline protection can come from retained native deny rules and
        # subscriptions as well as this file. Compare actual post-update DNS
        # results against it, rather than predicting from this candidate alone.
        guard(len(names), previous_count, baseline, baseline)
        probes = probe_snapshot(args.resolver, args.port)
        if args.native_root:
            docker = Native(args.native_root, stack / 'data/pihole', args.launcher)
        else:
            docker = Docker(args.container, stack / 'data/pihole')
        if not args.native_root and not args.container:
            container = docker.run('compose', '-f', str(stack / 'compose.yaml'), 'ps', '-q', 'pihole')
            if not container or '\n' in container:
                raise Refusal('Cannot identify exactly one running Pi-hole container')
            docker.container = container

        def verify():
            after = measurements(live, args.resolver, args.port)
            guard(len(names), previous_count, baseline, after)
            verify_probes(probes, probe_snapshot(args.resolver, args.port), names, args.resolver, args.port)
            summary['tests'] = {suite: {'live': len(before),
                                      'before': sum(before.values()),
                                      'after': sum(after[suite].values())}
                                for suite, before in baseline.items()}

        def verify_restored():
            # Startup after full restore needs time to open gravity.db.
            import time
            for attempt in range(5):
                try:
                    after = measurements(live, args.resolver, args.port)
                    if after != baseline:
                        raise Refusal('Restored DNS benchmark behavior differs from baseline')
                    verify_probes(probes, probe_snapshot(args.resolver, args.port))
                    return
                except Refusal:
                    if attempt == 4:
                        raise
                    time.sleep(1)

        try:
            # Identical content still needs full activation checks: a manual
            # subscription edit could have disabled or removed the managed list.
            activate(target, candidate, len(names), docker, verify, verify_restored)
            summary['result'] = 'verified'
            summary['verified_at'] = datetime.datetime.now(datetime.timezone.utc).isoformat()
            summary['source_sha256'] = source_hashes
            summary['allow_sha256'] = allow_digest
            atomic_write(folder / 'last-result.json', (json.dumps(summary, indent=2) + '\n').encode())
        finally:
            trim_backups(folder / 'backups')
        return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--stack', type=Path, default=Path('/srv/homelab'))
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--build-only', action='store_true', help='prepare candidate only; no Docker or DNS queries')
    mode.add_argument('--if-changed', action='store_true',
                      help='check source versions, refresh changes, and verify in full once per Vietnam day')
    parser.add_argument('--allow-file', type=Path, help='explicit additional simple @@ rules')
    parser.add_argument('--resolver', default='127.0.0.1')
    parser.add_argument('--port', type=int, default=1053)
    parser.add_argument('--upstream', default='192.0.2.53')
    parser.add_argument('--upstream-port', type=int, default=53)
    parser.add_argument('--container', help='defaults to the compose pihole service ID')
    parser.add_argument('--native-root', type=Path,
                        help='Pi-hole root filesystem run by svc.sh on the phone, instead of Docker')
    parser.add_argument('--launcher', type=Path, default=Path('/data/vsmart-native/bin/svc.sh'))
    args = parser.parse_args(argv)
    try:
        if not ipaddress.ip_address(args.resolver).is_loopback:
            raise Refusal('The managed Pi-hole resolver must be local loopback')
        if not 1 <= args.port <= 65535 or not 1 <= args.upstream_port <= 65535:
            raise Refusal('Invalid DNS port')
        return run_update(args)
    except (Refusal, OSError, sqlite3.Error, subprocess.SubprocessError, ImportError) as error:
        print(f'Refused: {error}', flush=True)
        return 1


if __name__ == '__main__':
    raise SystemExit(main())

# Parser adapted from the ESP32 HUD blocklist parser,
# in turn adapted from M-Abozaid/esp32-c3-adblock (MIT).
# Copyright (c) 2026 zed
# Permission is hereby granted, free of charge, to any person obtaining a copy
# of this software and associated documentation files (the "Software"), to deal
# in the Software without restriction, including without limitation the rights
# to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
# copies of the Software, and to permit persons to whom the Software is
# furnished to do so, subject to the following conditions:
# The above copyright notice and this permission notice shall be included in all
# copies or substantial portions of the Software.
# THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
# IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
# FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
# AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
# LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
# OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
# SOFTWARE.
