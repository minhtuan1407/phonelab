#!/usr/bin/env python3
"""Real HTTPS acceptance/soak checks; run in the isolated USB namespace.

Passwords and cookies stay in memory. Output contains selected metrics only.
Wi-Fi clients, carrier internet and physical power are separate human tests.
"""
import argparse
from datetime import datetime, timezone
import http.cookiejar
import json
import os
from pathlib import Path
import ssl
import time
import urllib.error
import urllib.request

ROOT = Path(__file__).resolve().parents[2]


def healthy_sample(sample):
    mode = sample.get('wifi_mode')
    wifi_ready = mode == 'AP' or mode == 'managed' and bool(sample.get('wifi_ipv4_addresses'))
    return (sample.get('reachable') is True and sample.get('stale') is False
            and sample.get('cores') == 4 and sample.get('wifi_state') == 'connected'
            and wifi_ready)


class Device:
    def __init__(self):
        self.access = json.loads((ROOT / 'secrets/service-access.json').read_text())
        self.origin = 'https://192.168.71.1:8443'
        context = ssl.create_default_context(cafile=str(ROOT / 'secrets/router-ca.crt'))
        self.client = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=context),
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.csrf = ''

    def request(self, path, body=None):
        headers = {'Origin': self.origin, 'X-CSRF-Token': self.csrf}
        data = None
        if body is not None:
            headers['Content-Type'] = 'application/json'
            data = json.dumps(body).encode()
        request = urllib.request.Request(self.origin + path, data=data, headers=headers)
        with self.client.open(request, timeout=12) as response:
            return json.load(response)

    def login(self):
        response = self.request('/api/login', {'username': self.access['web_username'], 'password': self.access['web_password']})
        self.csrf = response['csrf_token']

    def sample(self):
        try:
            status = self.request('/api/status')
        except urllib.error.HTTPError as error:
            if error.code != 401:
                raise
            self.login()
            status = self.request('/api/status')
        s = status['snapshot']
        return {'utc': datetime.now(timezone.utc).isoformat(), 'reachable': True,
                'uptime_seconds': s.get('uptime_seconds'), 'stale': s.get('stale'),
                'cores': s.get('cpu', {}).get('cores'), 'cpu_percent': s.get('cpu', {}).get('busy_percent'),
                'memory_available_bytes': (s.get('memory') or {}).get('available_bytes'),
                'disk_available_bytes': (s.get('storage') or {}).get('available_bytes'),
                'temperature_c': s.get('temperature_c'),
                'wifi_state': s.get('wifi', {}).get('state'), 'wifi_mode': s.get('wifi', {}).get('mode'),
                'wifi_ipv4_addresses': s.get('wifi', {}).get('ipv4_addresses', []),
                'modem_state': s.get('cellular', {}).get('state'),
                'data_connected': s.get('cellular', {}).get('data_connected'),
                'settings_state': status['settings_change'].get('state'), 'busy': status['busy']}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--hours', type=float, default=0, help='0 checks once; 24–48 runs the acceptance trial')
    args = parser.parse_args()
    if args.hours != 0 and not 24 <= args.hours <= 48:
        parser.error('Use a single check or a 24–48 hour trial.')
    os.umask(0o077)
    device = Device()
    if args.hours == 0:
        result = device.sample()
        print(json.dumps(result))
        return 0 if healthy_sample(result) else 1
    output = ROOT / 'cache' / ('soak-' + datetime.now(timezone.utc).strftime('%Y%m%dT%H%M%SZ'))
    output.mkdir(mode=0o700)
    start = time.monotonic()
    end = start + args.hours * 3600
    count = failures = resets = 0
    previous_uptime = None
    ranges = {}
    with (output / 'samples.jsonl').open('x', buffering=1) as log:
        while True:
            try:
                sample = device.sample()
                healthy = healthy_sample(sample)
                if not healthy:
                    failures += 1
                up = sample.get('uptime_seconds')
                if up is not None and previous_uptime is not None and up < previous_uptime:
                    resets += 1
                previous_uptime = up
                for name in ('memory_available_bytes', 'disk_available_bytes', 'temperature_c', 'cpu_percent'):
                    value = sample.get(name)
                    if isinstance(value, (int, float)):
                        lo, hi = ranges.get(name, (value, value))
                        ranges[name] = (min(lo, value), max(hi, value))
            except (OSError, ValueError, KeyError, urllib.error.URLError):
                failures += 1
                sample = {'utc': datetime.now(timezone.utc).isoformat(), 'reachable': False}
            count += 1
            log.write(json.dumps(sample) + '\n')
            result = {'started_utc': output.name.removeprefix('soak-'), 'elapsed_seconds': time.monotonic() - start,
                      'requested_hours': args.hours, 'samples': count, 'failed_samples': failures, 'uptime_resets': resets,
                      'metric_min_max': ranges, 'complete': time.monotonic() >= end,
                      'wifi_client_test': 'user_deferred', 'carrier_internet_test': 'user_deferred'}
            temporary = output / 'summary.tmp'
            temporary.write_text(json.dumps(result, indent=2) + '\n')
            temporary.replace(output / 'summary.json')
            if result['complete']:
                print(json.dumps(result))
                return 0 if failures == 0 and resets == 0 else 1
            time.sleep(min(60, max(0, end - time.monotonic())))


if __name__ == '__main__':
    raise SystemExit(main())
