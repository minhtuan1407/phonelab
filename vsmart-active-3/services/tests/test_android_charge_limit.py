"""Run the charge limit against a fake battery and MediaTek command file."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SOURCE = Path(__file__).parents[1] / 'android-charge-limit.sh'


class ChargeLimit(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        (self.tmp / 'bat').mkdir()
        self.cmd = self.tmp / 'cmd'
        self.cmd.write_text('0 0\n')

    def run_once(self, soc, temp=300, uv=4000000, arg='once'):
        for name, value in (('capacity', soc), ('temp', temp), ('voltage_now', uv)):
            (self.tmp / 'bat' / name).write_text(f'{value}\n')
        env = dict(os.environ, CL_CMD=str(self.cmd), CL_BAT=str(self.tmp / 'bat'),
                   CL_DIR=str(self.tmp / 'state'))
        subprocess.run(['sh', str(SOURCE), arg], env=env, check=True, capture_output=True)
        return self.cmd.read_text().strip()

    def test_hysteresis(self):
        self.assertEqual(self.run_once(79), '0 0')
        self.assertEqual(self.run_once(80), '0 1')
        self.assertEqual(self.run_once(77), '0 1')   # still off between limits
        self.assertEqual(self.run_once(75), '0 0')
        self.assertEqual(self.run_once(77), '0 0')   # still on between limits

    def test_heat_stops_but_low_battery_charges(self):
        self.assertEqual(self.run_once(60, temp=400), '0 1')
        self.assertEqual(self.run_once(60, temp=390), '0 1')  # not cool yet
        self.assertEqual(self.run_once(60, temp=370), '0 0')
        self.assertEqual(self.run_once(20, temp=450), '0 0')

    def test_bad_reading_and_pause_restore_charging(self):
        self.assertEqual(self.run_once(90), '0 1')
        self.assertEqual(self.run_once(''), '0 0')
        self.assertEqual(self.run_once(90), '0 1')
        self.assertEqual(self.run_once(90, arg='pause'), '0 0')
        self.assertEqual(self.run_once(90), '0 0')
        self.assertEqual(self.run_once(90, arg='resume'), '0 1')

    def test_sag_logged_once(self):
        self.run_once(100, uv=3552000)
        self.run_once(100, uv=3552000)
        log = (self.tmp / 'state' / 'events.log').read_text()
        self.assertEqual(log.count('WARNING voltage sag'), 1)


if __name__ == '__main__':
    unittest.main()
