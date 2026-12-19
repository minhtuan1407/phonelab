#!/usr/bin/env python3
"""Host-only integration check for the actual systemd success-gate directive.

Uses temporary user units and a marker, never the router or a real receipt.
Run explicitly on the Linux host with its user systemd manager available.
"""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import unittest
import uuid

ROOT = Path(__file__).resolve().parents[2]


class SupervisionTests(unittest.TestCase):
    def test_success_context_reaches_the_gate_before_sampler_start(self):
        base = Path(os.environ['XDG_RUNTIME_DIR']) / 'systemd/user'
        prefix = 'ufi-supervision-test-' + uuid.uuid4().hex[:10]
        source = prefix + '-source.service'
        sink = prefix + '-sink.service'
        paths = (base / source, base / sink)

        def command(*args, check=True):
            return subprocess.run(args, check=check, capture_output=True, text=True, timeout=15)

        with tempfile.TemporaryDirectory(prefix='supervision-', dir=ROOT / 'cache') as directory:
            folder = Path(directory)
            marker, context = folder / 'started', folder / 'context.json'
            checker = folder / 'context-check.py'
            checker.write_text(
                'import os,json,sys\nfrom pathlib import Path\n'
                "keys=('MONITOR_UNIT','MONITOR_SERVICE_RESULT','MONITOR_EXIT_CODE','MONITOR_EXIT_STATUS')\n"
                'values={key:os.environ.get(key) for key in keys}\n'
                f'Path({str(context)!r}).write_text(json.dumps(values))\n'
                f"expected={{'MONITOR_UNIT':{source!r},'MONITOR_SERVICE_RESULT':'success','MONITOR_EXIT_CODE':'exited','MONITOR_EXIT_STATUS':'0'}}\n"
                'sys.exit(0 if values==expected else 1)\n')
            # Keep the production lifecycle directive. Replace external work
            # with a context checker and marker so this never touches hardware.
            lines = []
            for line in (ROOT / 'tools/acceptance/ufi-router-soak.service').read_text().splitlines():
                key = line.partition('=')[0]
                if key == 'ConditionPathExists':
                    continue
                if key in ('ExecCondition', 'ExecStartPre'):
                    line = f'{key}=/usr/bin/python3 {checker}'
                elif key == 'ExecStart':
                    line = f'ExecStart=/usr/bin/touch {marker}'
                elif key == 'WorkingDirectory':
                    line = f'WorkingDirectory={folder}'
                elif key in ('StandardOutput', 'StandardError'):
                    line = f'{key}=null'
                elif key == 'RuntimeMaxSec':
                    line = 'RuntimeMaxSec=15'
                lines.append(line)
            try:
                paths[0].write_text(f'[Unit]\nOnSuccess={sink}\n[Service]\nType=simple\nExecStart=/usr/bin/true\n')
                paths[1].write_text('\n'.join(lines) + '\n')
                command('systemctl', '--user', 'daemon-reload')
                command('systemctl', '--user', 'start', source)
                end = time.monotonic() + 5
                while not marker.exists() and time.monotonic() < end:
                    time.sleep(.05)
                observed = json.loads(context.read_text()) if context.exists() else {}
                self.assertTrue(marker.exists(), f'success gate blocked a valid callback: {observed}')
                self.assertEqual(observed['MONITOR_UNIT'], source)
                self.assertEqual(observed['MONITOR_EXIT_CODE'], 'exited')
            finally:
                command('systemctl', '--user', 'stop', source, sink, check=False)
                command('systemctl', '--user', 'reset-failed', source, sink, check=False)
                for path in paths:
                    path.unlink(missing_ok=True)
                command('systemctl', '--user', 'daemon-reload')


if __name__ == '__main__':
    unittest.main()
