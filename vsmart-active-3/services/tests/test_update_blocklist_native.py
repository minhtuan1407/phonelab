"""The native Pi-hole backend builds chroot and launcher commands, not Docker ones."""
from pathlib import Path
import subprocess
import sys
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).parents[1]))
import update_blocklist as ub


class Native(unittest.TestCase):
    def setUp(self):
        self.calls = []
        def fake(argv, **kw):
            self.calls.append(argv)
            out = 'pihole running' if argv[-2:] == ['status', 'pihole'] else '1|3|3'
            return subprocess.CompletedProcess(argv, 0, out, '')
        patch = mock.patch.object(ub.subprocess, 'run', side_effect=fake)
        patch.start(); self.addCleanup(patch.stop)
        self.n = ub.Native(Path('/data/vsmart-native/rootfs/pihole'),
                           Path('/data/vsmart-native/data/pihole'), Path('/x/svc.sh'))

    def test_sql_runs_in_chroot(self):
        self.n.sql('SELECT 1;')
        argv = self.calls[0]
        self.assertEqual(argv[:2], [ub.Native.BUSYBOX, 'env'])
        self.assertIn('chroot', argv)
        self.assertEqual(argv[-4:], ['pihole-FTL', 'sqlite3', '/etc/pihole/gravity.db', 'SELECT 1;'])
        self.assertNotIn('docker', ' '.join(argv))

    def test_apply_checks_count_and_reloads(self):
        self.n.apply(3)
        self.assertEqual(self.calls[0][-2:], ['pihole', '-g'])
        self.assertEqual(self.calls[-1][-2:], ['pihole', 'reloaddns'])

    def test_apply_refuses_wrong_count(self):
        with self.assertRaises(ub.Refusal):
            self.n.apply(4)

    def test_lifecycle_uses_launcher(self):
        self.n.stop(); self.n.start()
        self.assertTrue(self.n.is_running())
        self.assertEqual([c[-2:] for c in self.calls], [['stop', 'pihole'], ['start', 'pihole'], ['status', 'pihole']])


if __name__ == '__main__':
    unittest.main()
