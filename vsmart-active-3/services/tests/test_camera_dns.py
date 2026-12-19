"""Check the Pi-hole rules for the main photo name, retired alias and paused camera."""
from contextlib import contextmanager
from pathlib import Path
import shlex
import shutil
import socket
import subprocess
import tempfile
import time
import unittest

import yaml


@contextmanager
def resolver(*options):
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        port = sock.getsockname()[1]
    args = ['dnsmasq', '--no-daemon', '--conf-file=/dev/null', '--no-resolv',
            '--no-hosts', '--bind-interfaces', '--listen-address=127.0.0.1',
            f'--port={port}', '--log-queries', *options]
    with tempfile.TemporaryFile(mode='w+') as log, subprocess.Popen(
            args, stdout=log, stderr=log) as child:
        try:
            deadline = time.monotonic() + 3
            while time.monotonic() < deadline and child.poll() is None:
                try:
                    with socket.create_connection(('127.0.0.1', port), timeout=0.1):
                        break
                except OSError:
                    time.sleep(0.02)
            else:
                log.seek(0)
                raise RuntimeError(f'dnsmasq failed to start: {log.read()}')
            yield str(port), log
        finally:
            child.terminate()


@unittest.skipUnless(shutil.which('dnsmasq') and shutil.which('dig'), 'requires dnsmasq and dig')
class CameraDnsTest(unittest.TestCase):
    def test_only_primary_photo_name_resolves_locally(self):
        compose = yaml.safe_load((Path(__file__).parents[1] / 'compose.yaml').read_text())
        command = shlex.split(compose['services']['pihole']['environment'].get('FTL_CMD', 'no-daemon'))
        spec = (Path(__file__).parents[1] / 'native/specs/pihole.conf').read_text()
        self.assertIn('FTL_CMD=' + ' '.join(command) + '\n', spec)
        options = command[command.index('--') + 1:] if '--' in command else []

        with tempfile.TemporaryDirectory() as tmp, resolver(
                '--host-record=camera.lab.example.org,203.0.113.55,2001:db8::55',
                '--dns-rr=camera.lab.example.org,64,000100', '--dns-rr=camera.lab.example.org,65,000100',
                '--host-record=www.camera.lab.example.org,203.0.113.80',
                '--host-record=photo.lab.example.org,203.0.113.81,2001:db8::81',
                '--host-record=photo-lan.lab.example.org,203.0.113.82,2001:db8::82',
                '--dns-rr=photo.lab.example.org,65,000100',
                '--host-record=other.camera,198.51.100.8') as (upstream, log):
            hosts = Path(tmp) / 'custom.list'
            hosts.write_text('192.0.2.17 printer.home.arpa\n')
            with resolver(f'--addn-hosts={hosts}', f'--server=127.0.0.1#{upstream}', *options) as (port, _):
                def dig(name, record_type):
                    return subprocess.check_output(
                        ['dig', '@127.0.0.1', '-p', port, name, record_type,
                         '+time=1', '+tries=1', '+noall', '+answer', '+authority', '+comments'], text=True)

                host = 'photo.lab.example.org.'
                answer = dig(host, 'A')
                self.assertIn('ANSWER: 1, AUTHORITY: 0', answer)
                self.assertRegex(answer, r'\s60\s+IN\s+A\s+192\.168\.50\.55\s')
                for rrtype in ('AAAA', 'SVCB', 'HTTPS'):
                    with self.subTest(host=host, rrtype=rrtype):
                        answer = dig(host, rrtype)
                        self.assertIn('status: NOERROR', answer)
                        self.assertIn('ANSWER: 0, AUTHORITY: 0', answer)

                for label in ('camera', 'photo-lan'):
                    for rrtype in ('A', 'AAAA', 'SVCB', 'HTTPS'):
                        with self.subTest(retired=label, rrtype=rrtype):
                            answer = dig(f'{label}.lab.example.org.', rrtype)
                            self.assertIn('status: NXDOMAIN', answer)
                            self.assertIn('ANSWER: 0, AUTHORITY: 0', answer)
                self.assertIn('status: NXDOMAIN', dig('www.camera.lab.example.org.', 'A'))
                self.assertIn('192.0.2.17', dig('printer.home.arpa.', 'A'))
                self.assertIn('198.51.100.8', dig('other.camera.', 'A'))
                log.seek(0)
                queries = [line for line in log if 'query[' in line]
                self.assertFalse(any(' camera.lab.example.org ' in line or ' www.camera.lab.example.org ' in line for line in queries), queries)
                self.assertFalse(any(' photo.lab.example.org ' in line or ' photo-lan.lab.example.org ' in line for line in queries), queries)
                self.assertTrue(any(' other.camera ' in line for line in queries), queries)
