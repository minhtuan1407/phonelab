"""Run the root VM monitor against bounded Android command boundaries."""
import fcntl
import json
import os
from pathlib import Path
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest


SOURCE = Path(__file__).parents[1] / 'android-vm-guard.sh'


ANDROID = r'''
import fcntl, json, os, pathlib, sys, time
command = pathlib.Path(sys.argv[0]).name
args = sys.argv[1:]
root = pathlib.Path(os.environ['VM_TEST_ROOT'])
with (root/'android.lock').open('a') as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    path = root/'android.json'
    d = json.loads(path.read_text())
    code = 0
    output = ''
    delay = 0
    if command == 'getprop':
        output = {'ro.product.device': d['device'], 'ro.adb.secure': '1',
                  'sys.boot_completed': str(d['boot'])}.get(args[0], '')
    elif command == 'content':
        assert args == ['call', '--uri', 'content://com.excp.podroid.control', '--method', 'state'], args
        code = d['provider_exit']
        delay = d['provider_delay']
        output = d['provider_raw']
        if output is None:
            output = ('Result: Bundle[{result=ok vm='+d['vm']+' backend='+d['backend']+
                      ' selection=QEMU stage=Ready forwards=tcp:8080:8080 vc=34 uml=passed}]')
    elif command == 'pidof':
        assert args == ['libqemu-system-aarch64.so'], args
        output = d['qemu']
        code = d['pidof_exit'] if d['pidof_exit'] is not None else (0 if output else 1)
        delay = d.get('pidof_delay', 0)
        if delay:
            d['sleeping_pidof_pid'] = os.getpid()
    elif command == 'cmd':
        assert args == ['activity', 'start', '--user', '0', '-a', 'com.excp.podroid.action.START_VM', '-p', 'com.excp.podroid'], args
        d['starts'] += 1
        code = d['start_exit']
        if code == 0 and d['start_effect']:
            d['vm'] = 'starting'
            d['qemu'] = '4567'
        output = 'Starting: Intent { act=com.excp.podroid.action.START_VM }'
    elif command == 'logcat':
        output = 'I am_proc_died: [0,123,com.excp.podroid,0,0]\nI am_proc_died: [0,777,unrelated.app,0,0]'
    elif command == 'log':
        pass
    else:
        raise AssertionError((command, args))
    path.write_text(json.dumps(d))
time.sleep(delay)
if output:
    print(output)
sys.exit(code)
'''


BUSYBOX = r'''
import os, pathlib, shutil, sys
args = sys.argv[1:]
assert args
if args[0] == 'timeout':
    # Keep the real timeout/kill behavior, with a shorter deadline in tests.
    index = 1
    while args[index].startswith('-'):
        index += 2
    if pathlib.Path(args[index+1]).name in ['content', 'cmd']:
        args[index] = str(min(float(args[index]), 0.6))
if args[0] == 'sleep':
    args[1] = '0.03'
if args[0] == 'timeout':
    # BusyBox signals its immediate child. GNU timeout's process-group behavior
    # would hide orphaned workers and inherited file locks.
    os.execv(os.environ['VM_TEST_BUSYBOX'], ['busybox']+args)
os.execv(shutil.which(args[0]), args)
'''


class VmGuardTests(unittest.TestCase):
    def setUp(self):
        self.assertTrue(SOURCE.exists(), 'Root VM recovery guard has not been implemented')
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.bin = self.root/'bin'
        self.bin.mkdir()
        self.state = self.root/'private'
        self.state.mkdir()
        (self.state/'enabled').touch(mode=0o600)
        self.image = self.root/'storage.img'
        self.image.write_bytes(b'existing VM disk; never replace')
        (self.root/'console.log').write_text('existing boot receipt\n')
        self.uptime = self.root/'uptime'
        self.boot_id = self.root/'boot-id'
        self.boot_id.write_text('boot-one\n')
        self.wake_lock = self.root/'wake_lock'
        self.wake_unlock = self.root/'wake_unlock'
        self.wake_lock.touch()
        self.wake_unlock.touch()
        self.clock(1000)
        self.android = self.root/'android.json'
        self.android.write_text(json.dumps({
            'device': 'coconut', 'boot': 1, 'vm': 'idle', 'backend': 'qemu',
            'qemu': '', 'pidof_exit': None, 'provider_exit': 0,
            'provider_raw': None, 'provider_delay': 0,
            'starts': 0, 'start_exit': 0, 'start_effect': True,
        }))
        for command in ['getprop', 'content', 'pidof', 'cmd', 'logcat', 'log']:
            self.executable(command, ANDROID)
        self.executable('busybox', BUSYBOX)
        text = SOURCE.read_text()
        replacements = {
            '/data/adb/magisk/busybox': str(self.bin/'busybox'),
            '/data/adb/vsmart-vm-guard': str(self.state),
            '/data/user/0/com.excp.podroid/files/storage.img': str(self.image),
            '/data/user/0/com.excp.podroid/files/console.log': str(self.root/'console.log'),
            '/proc/sys/kernel/random/boot_id': str(self.boot_id),
            '/proc/uptime': str(self.uptime),
            '/sys/power/wake_lock': str(self.wake_lock),
            '/sys/power/wake_unlock': str(self.wake_unlock),
            '/system/bin/sh': '/bin/sh',
            '/system/bin/content': str(self.bin/'content'),
            '/system/bin/cmd': str(self.bin/'cmd'),
            '/system/bin/pidof': str(self.bin/'pidof'),
        }
        for before, after in replacements.items():
            text = text.replace(before, after)
        self.script = self.root/'guard.sh'
        self.script.write_text(text)
        self.env = {**os.environ, 'PATH': str(self.bin)+':'+os.environ['PATH'],
                    'VM_TEST_ROOT': str(self.root),
                    'VM_TEST_BUSYBOX': shutil.which('busybox') or '/usr/bin/busybox'}

    def executable(self, name, body):
        p = self.bin/name
        p.write_text('#!'+sys.executable+'\n'+body)
        p.chmod(0o755)

    def change(self, **values):
        with (self.root/'android.lock').open('a') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            d = json.loads(self.android.read_text())
            d.update(values)
            self.android.write_text(json.dumps(d))

    def clock(self, value):
        self.uptime.write_text(str(value)+'.00 0.00\n')

    def run_guard(self, command='check', expected=0):
        p = subprocess.run(['sh', str(self.script), command], env=self.env,
                           capture_output=True, text=True, timeout=5)
        self.assertEqual(p.returncode, expected, p.stdout+p.stderr)
        return p

    def status(self):
        p = self.run_guard('status')
        return dict(line.split('=', 1) for line in p.stdout.splitlines() if '=' in line)

    def starts(self):
        return json.loads(self.android.read_text())['starts']

    def confirm_absence(self, command='check'):
        self.run_guard(command)
        self.clock(1030)
        self.run_guard(command)

    def test_only_confirmed_absence_starts_the_existing_disk(self):
        original = self.image.read_bytes()
        self.run_guard()
        self.assertEqual(self.starts(), 0)
        self.clock(1030)
        self.run_guard()
        self.assertEqual(self.starts(), 1)
        self.assertEqual(self.status()['result'], 'restart_requested')
        self.assertEqual(self.image.read_bytes(), original)

    def test_existing_qemu_never_starts_another_even_with_idle_provider(self):
        self.change(qemu='2468')
        self.confirm_absence()
        self.assertEqual(self.starts(), 0)
        self.assertEqual(self.status()['result'], 'live_qemu')

    def test_running_and_starting_states_never_trigger_recovery(self):
        for state in ['running', 'starting']:
            with self.subTest(state=state):
                self.change(vm=state)
                self.confirm_absence()
                self.assertEqual(self.starts(), 0)

    def test_bad_provider_reply_breaks_the_consecutive_absence_sequence(self):
        self.run_guard()
        self.change(provider_raw='Error: provider unavailable')
        self.clock(1030)
        self.run_guard()
        self.change(provider_raw=None)
        self.clock(1060)
        self.run_guard()
        self.assertEqual(self.starts(), 0)
        self.clock(1090)
        self.run_guard()
        self.assertEqual(self.starts(), 1)

    def test_provider_failure_and_changed_backend_never_start(self):
        for values in [{'provider_exit': 1}, {'backend': 'uml'},
                       {'provider_raw': 'Result: Bundle[{result=ok vm=weird backend=qemu selection=QEMU stage=Ready}]'}]:
            with self.subTest(values=values):
                self.change(**{'provider_exit': 0, 'backend': 'qemu', 'provider_raw': None, **values})
                self.confirm_absence()
                self.assertEqual(self.starts(), 0)

    def test_truncated_provider_response_cannot_authorize_a_start(self):
        self.change(provider_raw='result=ok vm=idle backend=qemu selection=QEMU ')
        self.confirm_absence('check-locked')
        self.assertEqual(self.starts(), 0)

    def test_actual_uml_backend_cannot_be_overridden_by_matching_trailing_text(self):
        self.change(provider_raw='Result: Bundle[{result=ok vm=idle backend=uml selection=UML stage=Ready forwards=none vc=34 uml=passed}] backend=qemu selection=QEMU ')
        self.confirm_absence('check-locked')
        self.assertEqual(self.starts(), 0)

    def test_provider_error_after_valid_response_cannot_authorize_a_start(self):
        self.change(provider_raw='Result: Bundle[{result=ok vm=idle backend=qemu selection=QEMU stage=Ready forwards=none vc=34 uml=passed}]\nError: provider unavailable')
        self.confirm_absence('check-locked')
        self.assertEqual(self.starts(), 0)

    def test_hung_provider_has_a_deadline_and_does_not_start(self):
        self.change(provider_delay=10)
        self.confirm_absence()
        self.assertEqual(self.starts(), 0)
        self.assertEqual(self.status()['result'], 'probe_failed')

    def test_qemu_lookup_error_is_not_treated_as_absence(self):
        self.change(pidof_exit=2)
        self.confirm_absence()
        self.assertEqual(self.starts(), 0)

    def test_missing_or_empty_storage_never_creates_a_new_disk(self):
        self.image.unlink()
        self.confirm_absence()
        self.assertEqual(self.starts(), 0)
        self.assertFalse(self.image.exists())
        self.image.touch()
        self.clock(1060)
        self.run_guard()
        self.assertEqual(self.starts(), 0)
        self.assertEqual(self.image.stat().st_size, 0)

    def test_android_boot_completion_is_required(self):
        self.change(boot=0)
        self.confirm_absence()
        self.assertEqual(self.starts(), 0)
        self.change(boot=1)
        self.clock(1060)
        self.run_guard()
        self.assertEqual(self.starts(), 0)
        self.clock(1090)
        self.run_guard()
        self.assertEqual(self.starts(), 1)

    def test_pause_is_persistent_and_resume_rearms_confirmed_recovery(self):
        self.run_guard('pause')
        self.confirm_absence()
        self.assertEqual(self.starts(), 0)
        self.assertFalse((self.state/'enabled').exists())
        self.boot_id.write_text('boot-two\n')
        self.clock(20)
        self.run_guard()
        self.assertEqual(self.starts(), 0)
        self.run_guard('resume')
        self.run_guard()
        self.assertEqual(self.starts(), 0)
        self.clock(50)
        self.run_guard()
        self.assertEqual(self.starts(), 1)

    def test_unarmed_installation_does_not_enable_itself(self):
        (self.state/'enabled').unlink()
        self.confirm_absence()
        self.assertEqual(self.starts(), 0)
        self.assertFalse((self.state/'enabled').exists())

    def test_enabled_monitor_holds_its_own_wake_lock_and_pause_releases_it(self):
        self.change(vm='running', qemu='2468')
        self.run_guard()
        self.assertEqual(self.wake_lock.read_text().strip(), 'vsmart_vm_guard')
        self.run_guard('pause')
        self.assertEqual(self.wake_unlock.read_text().strip(), 'vsmart_vm_guard')

    def test_missing_wake_lock_interface_refuses_to_arm(self):
        (self.state/'enabled').unlink()
        self.wake_lock.unlink()
        self.run_guard('resume', expected=1)
        self.assertFalse((self.state/'enabled').exists())
        self.confirm_absence()
        self.assertEqual(self.starts(), 0)

    def test_failed_starts_back_off_and_rapid_checks_do_not_bypass_delay(self):
        self.change(start_effect=False, start_exit=1)
        self.confirm_absence()
        self.assertEqual(self.starts(), 1)
        for when in [1060, 1090, 1209]:
            self.clock(when)
            self.run_guard()
            self.assertEqual(self.starts(), 1)
        self.clock(1210)
        self.run_guard()
        self.assertEqual(self.starts(), 2)
        self.clock(1569)
        self.run_guard()
        self.assertEqual(self.starts(), 2)
        self.clock(1570)
        self.run_guard()
        self.assertEqual(self.starts(), 3)

    def test_new_boot_discards_old_monotonic_backoff(self):
        self.change(start_effect=False)
        self.confirm_absence()
        self.boot_id.write_text('boot-two\n')
        self.clock(10)
        self.run_guard()
        self.assertEqual(self.starts(), 1)
        self.clock(40)
        self.run_guard()
        self.assertEqual(self.starts(), 2)

    def test_five_minutes_running_resets_failure_backoff(self):
        self.change(start_effect=False)
        self.confirm_absence()
        self.change(vm='running', qemu='2468')
        self.clock(1040)
        self.run_guard()
        self.clock(1340)
        self.run_guard()
        self.change(vm='idle', qemu='')
        self.clock(1350)
        self.run_guard()
        self.clock(1380)
        self.run_guard()
        self.assertEqual(self.starts(), 2)
        self.assertEqual(self.status()['next_attempt_uptime'], '1560')

    def test_concurrent_checks_cannot_start_duplicate_vms(self):
        self.run_guard()
        self.clock(1030)
        jobs = [subprocess.Popen(['sh', str(self.script), 'check'], env=self.env,
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE) for _ in range(6)]
        for job in jobs:
            out, err = job.communicate(timeout=6)
            self.assertIn(job.returncode, [0, 1], (out, err))
        self.assertEqual(self.starts(), 1)

    def test_kernel_lock_rejects_a_second_monitor(self):
        with (self.state/'guard.lock').open('a') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.run_guard('guard', expected=1)
        self.assertEqual(self.starts(), 0)

    def start_monitor(self):
        job = subprocess.Popen(['sh', str(self.script), 'guard'], env=self.env,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                               start_new_session=True)
        def cleanup():
            try:
                os.killpg(job.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            job.communicate(timeout=3)
        self.addCleanup(cleanup)
        return job

    def wait_for(self, predicate):
        deadline = time.monotonic()+4
        while time.monotonic() < deadline:
            if predicate():
                return
            time.sleep(0.03)
        self.fail('Monitor did not reach the expected condition')

    def test_orderly_monitor_stop_releases_the_named_wake_lock(self):
        self.change(vm='running', qemu='2468')
        job = self.start_monitor()
        self.wait_for(lambda: (self.state/'status').exists())
        pid = int((self.state/'monitor.pid').read_text())
        os.kill(pid, signal.SIGTERM)
        job.communicate(timeout=3)
        self.assertEqual(self.wake_unlock.read_text().strip(), 'vsmart_vm_guard')

    def test_monitor_retries_after_an_individual_check_fails(self):
        self.change(vm='running', qemu='2468')
        with (self.state/'check.lock').open('a') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            job = self.start_monitor()
            self.wait_for(lambda: (self.state/'events.log').exists())
            self.assertIn('check_failed', (self.state/'events.log').read_text())
            fcntl.flock(lock, fcntl.LOCK_UN)
            self.wait_for(lambda: (self.state/'status').exists())
        self.assertIsNone(job.poll())
        self.assertEqual(self.status()['result'], 'running')

    def test_busybox_deadline_releases_check_lock_after_a_hung_child(self):
        self.script.write_text(self.script.read_text().replace('timeout -k 2 40', 'timeout -k 2 2'))
        self.change(vm='running', qemu='2468', pidof_delay=10)
        job = self.start_monitor()
        self.wait_for(lambda: (self.state/'events.log').exists())
        self.assertIn('check_failed', (self.state/'events.log').read_text())
        sleeping_pid = json.loads(self.android.read_text())['sleeping_pidof_pid']
        self.change(pidof_delay=0)
        self.wait_for(lambda: (self.state/'status').exists())
        self.assertEqual(self.status()['result'], 'running')
        self.assertIsNone(job.poll())
        def child_exited():
            stat = Path('/proc')/str(sleeping_pid)/'stat'
            try:
                return stat.read_text().split()[2] == 'Z'
            except FileNotFoundError:
                return True
        self.wait_for(child_exited)

    def test_state_and_failure_receipts_are_private_and_bounded(self):
        (self.state/'events.log').write_text('x'*90000)
        (self.root/'console.log').write_text('boot line\n'*15000)
        self.confirm_absence()
        for name in ['status', 'runtime', 'events.log', 'events.previous.log', 'failure.log']:
            path = self.state/name
            self.assertTrue(path.exists(), name)
            self.assertEqual(path.stat().st_mode & 0o777, 0o600, name)
            self.assertLessEqual(path.stat().st_size, 65536, name)
        receipt = (self.state/'failure.log').read_text()
        self.assertIn('com.excp.podroid', receipt)
        self.assertNotIn('unrelated.app', receipt)

    def test_other_phone_is_refused_without_starting_any_vm(self):
        self.change(device='another_phone')
        self.run_guard(expected=1)
        self.assertEqual(self.starts(), 0)


if __name__ == '__main__':
    unittest.main()
