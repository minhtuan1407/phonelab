"""Offline checks only. No device access, APK downloads or stress workers."""
import contextlib
from importlib.machinery import SourceFileLoader
from importlib.util import module_from_spec, spec_from_loader
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

SOURCE = Path(__file__).resolve().parents[1] / 'native/vsmart-fp32'
SPEC = spec_from_loader('fp32', SourceFileLoader('fp32', str(SOURCE)))
fp = module_from_spec(SPEC)
SPEC.loader.exec_module(fp)


def output(*argv):
    stream = io.StringIO()
    with contextlib.redirect_stdout(stream):
        fp.main(list(argv))
    return stream.getvalue()


class Results(unittest.TestCase):
    def test_real_time_column_and_separate_worker_metric(self):
        # Synthetic row. Only the real-time bogo rate belongs in the conversion.
        log = ('stress-ng: metrc: [12] fp 17722 2.00 3.99 0.01 8859.86 4430.22 99.99 1600\n'
               'stress-ng: metrc: [12] fp 2330.48 Mfp-ops per sec, float multiply\n')
        self.assertAlmostEqual(fp.fp32_rate(log), 4.64511827968)
        for bad in ('', log * 2, log.replace('2.00', '0.25'), log.replace('8859.86', '0.00')):
            with self.subTest(bad=bad), self.assertRaises(RuntimeError):
                fp.fp32_rate(bad)

    def test_example_no_phone_and_no_local_result(self):
        with tempfile.TemporaryDirectory() as td, patch.object(fp, 'LAST', Path(td) / 'last'), \
                patch.object(fp, 'on_vsmart', side_effect=AssertionError):
            example = output('--example')
            for pair, value in zip(('0 + 1', '2 + 3', '4 + 5', '6 + 7'),
                                   ('4.64', '4.65', '3.32', '3.24')):
                self.assertIn(f'| Core {pair} | {value} GFLOPS |', example)
            self.assertIn('15.85 GFLOPS', example)
            self.assertIn('separate', example)
            self.assertNotIn('GFLOPS', output('--last'))
            self.assertFalse(fp.LAST.exists())
            fp.LAST.write_text(json.dumps(['sample', [1, 2, 3, 4]]))
            self.assertIn('10.00 GFLOPS', output('--last'))
            self.assertNotIn('15.85 GFLOPS', output('--last'))
            with self.assertRaises(RuntimeError):
                fp.table([1, 2, 3])

    def test_manifest_is_pinned_and_read_only(self):
        with patch.object(fp, 'on_vsmart', side_effect=AssertionError):
            entries = output('--manifest').splitlines()
        self.assertEqual(len(set(entries)), 5)
        for line in entries:
            self.assertRegex(line, r'^[a-f0-9]{64}  (main|community)/aarch64/[\w.-]+\.apk$')
        self.assertIn('/stress-ng-0.17.08-r0.apk', '\n'.join(entries))


class Guards(unittest.TestCase):
    def test_power_and_cpu_limits(self):
        state = dict(status='Charging', data_role='host', power_role='sink',
                     ADC_Charger_Voltage='4800', voltage_now='4100000', temp='285',
                     scaling_max_freq='1326000')
        with patch.object(fp, 'read', side_effect=lambda path: state[Path(path).name]):
            fp.check_power()
            for name, value in (('status', 'Discharging'), ('data_role', 'device'),
                                ('power_role', 'source'), ('ADC_Charger_Voltage', '4699'),
                                ('voltage_now', '4029999'), ('temp', '340'),
                                ('scaling_max_freq', '2000000')):
                with self.subTest(name=name), patch.dict(state, {name: value}):
                    with self.assertRaises(RuntimeError):
                        fp.check_power()

    def test_storage_hold_and_active_connections(self):
        ports = [22, 53, 443, 2283, 2284, 12283, 15434, 16384]
        rows = ['header'] + [f'0: 0:{port:04X} 0:0 0A' for port in ports]
        values = {'immich-boot.state': 'session online complete',
                  'immich-reconnect.state': 'session watching idle',
                  'tcp': '\n'.join(rows), 'tcp6': 'header', 'meminfo': 'MemAvailable: 1048576 kB'}
        with tempfile.TemporaryDirectory() as td, patch.object(fp, 'BASE', Path(td)), \
                patch.object(fp, 'read', side_effect=lambda path: values[Path(path).name]):
            fp.check_phone('session')
            for name, value in (('tcp', '\n'.join(rows[:-1])),
                                ('tcp6', 'header\n0: 0:01BB 0:0 01'),
                                ('immich-reconnect.state', 'session recovery'),
                                ('immich-boot.state', 'previous online complete'),
                                ('meminfo', 'MemAvailable: 2048 kB')):
                with self.subTest(name=name), patch.dict(values, {name: value}):
                    with self.assertRaises(RuntimeError):
                        fp.check_phone('session')
            (fp.BASE / '.no-uploads').touch()
            with self.assertRaises(RuntimeError):
                fp.check_phone('session')

    def test_changed_disk_stops_only_the_benchmark(self):
        with contextlib.redirect_stderr(io.StringIO()), \
                patch.object(fp, 'check_phone'), patch.object(fp, 'check_power'), \
                patch.object(fp, 'disks', side_effect=[1, 1, 1, 1, 2]), \
                patch.object(fp.time, 'sleep'), patch.object(fp.subprocess, 'Popen') as launch, \
                patch.object(fp.os, 'killpg') as terminate:
            worker = launch.return_value
            worker.poll.return_value = None
            worker.pid = 123
            with self.assertRaisesRegex(RuntimeError, 'Disk counters changed'):
                fp.measure(Path('/example'), (2, 3), 'session', 1)
            self.assertTrue(launch.call_args.kwargs['start_new_session'])
            args = launch.call_args.args[0]
            for flag, value in (('--fp', '2'), ('--timeout', '2s'), ('--fp-method', 'floatmul')):
                self.assertEqual(args[args.index(flag) + 1], value)
            terminate.assert_called_once_with(worker.pid, fp.signal.SIGTERM)


if __name__ == '__main__':
    unittest.main()
