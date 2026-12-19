"""Run the actual host hook with command stubs and a private sysctl file."""
import os
import fcntl
import json
import shutil
import sys
from contextlib import contextmanager
from pathlib import Path
import shlex
import subprocess
import tempfile
import time
import unittest


class StartupOrderingTests(unittest.TestCase):
    def test_filters_precede_low_port_binding_and_boot_wait(self):
        self.check_boot()

    def test_vpn_rule_failure_does_not_interrupt_existing_boot_services(self):
        self.check_boot(vpn_fails=True)

    def test_screen_guard_starts_only_after_the_debug_service(self):
        self.check_boot(screen=True)

    def check_boot(self, vpn_fails=False, screen=False):
        source = Path(__file__).parents[1]/'android-startup.sh'
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp); commands = root/'bin'; commands.mkdir()
            port = root/'port'; port.write_text('1024\n')
            log = root/'events'; counter = root/'boot-count'
            common = 'printf "%s port=%s\\n" "$0 $*" "$(cat "$TEST_PORT")" >> "$TEST_LOG"\n'
            for name in ['iptables', 'ip6tables', 'getprop', 'sleep', 'setprop', 'stop', 'start', 'log', 'busybox']:
                body = '#!/bin/sh\n' + common
                if name == 'getprop':
                    body += '''case "$1" in
ro.product.device) echo coconut ;;
ro.adb.secure) echo 1 ;;
sys.boot_completed)
 if [ -f "$TEST_COUNT" ]; then echo 1; else : > "$TEST_COUNT"; echo 0; fi ;;
service.adb.tcp.port) echo 0 ;;
esac
'''
                elif name == 'busybox':
                    body += 'exit 0\n'
                elif name in ['iptables', 'ip6tables']:
                    body += 'case " $* " in *" -C "*) exit 1;; esac\n'
                path = commands/name; path.write_text(body); path.chmod(0o755)
            script = root/'hook.sh'
            if screen:
                guard = commands / 'screen-off.sh'
                guard.write_text('#!/bin/sh\nexit 0\n')
                guard.chmod(0o700)
            private = root/'private'
            private.mkdir()
            vpn_hook = private/'algo-access.sh'
            vpn_hook.write_text('#!/bin/sh\n' + common + f'exit {int(vpn_fails)}\n')
            vpn_hook.chmod(0o700)
            script.write_text(source.read_text().replace('/proc/sys/net/ipv4/ip_unprivileged_port_start', shlex.quote(str(port))).replace('/data/adb/magisk/busybox', str(commands/'busybox')).replace('/data/adb/vsmart-server', str(root/'private')).replace('/data/vsmart-native/bin', str(commands)).replace('/system/bin/sh', '/bin/sh'))
            env = {**os.environ, 'PATH': str(commands)+':'+os.environ['PATH'],
                   'TEST_PORT': str(port), 'TEST_LOG': str(log), 'TEST_COUNT': str(counter)}
            subprocess.run(['sh', str(script)], env=env, check=True, timeout=5)
            if screen:
                for _ in range(50):
                    if 'screen-off.sh guard' in log.read_text():
                        break
                    time.sleep(0.02)
            events = log.read_text().splitlines()
            launches = [i for i, l in enumerate(events) if 'screen-off.sh guard' in l]
            self.assertEqual(len(launches), int(screen))
            if screen:
                self.assertLess(next(i for i, l in enumerate(events) if 'start adbd' in l), launches[0])
            ipv4 = next(i for i, line in enumerate(events) if '/iptables -w 5 -I INPUT ' in line)
            ipv6 = next(i for i, line in enumerate(events) if '/ip6tables -w 5 -I INPUT ' in line)
            boot = next(i for i, line in enumerate(events) if 'getprop sys.boot_completed' in line)
            vpn = [i for i, line in enumerate(events) if '/algo-access.sh' in line]
            self.assertEqual(len(vpn), 1)
            self.assertLess(max(ipv4, ipv6), vpn[0])
            self.assertLess(vpn[0], boot)
            self.assertTrue(all('port=1024' in line for line in events if '/iptables ' in line or '/ip6tables ' in line))
            self.assertIn('port=0', events[boot])
            self.assertEqual(port.read_text(), '0\n')
            if vpn_fails:
                self.assertTrue(any('VPN rule repair failed' in line for line in events))
                self.assertTrue(any('start adbd' in line for line in events))


class FirewallGuardTests(unittest.TestCase):
    """Exercise later table resets using a stateful command boundary."""

    @contextmanager
    def environment(self, scenario='jump'):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            commands = root/'bin'; commands.mkdir()
            state = root/'firewall.json'
            state.write_text(json.dumps({
                'v4': {'chain': True, 'marker': True, 'hook': True, 'rules': []},
                'v6': {'chain': True, 'marker': True, 'hook': True, 'rules': []},
                'ticks': 0, 'scenario': scenario, 'events': [], 'fail_inserts': 0, 'fail_checks': 0,
            }))
            initial=json.loads(state.read_text())
            for item in [initial['v4'], initial['v6']]:
                item['ssh22']=scenario!='legacyssh'
                item['web_ports']=[] if scenario=='legacyweb' else ['80','443','18080','18443']
            state.write_text(json.dumps(initial))
            iptables = r'''
import json, os, pathlib, sys
path=pathlib.Path(os.environ['TEST_FIREWALL'])
data=json.loads(path.read_text())
family='v6' if pathlib.Path(sys.argv[0]).name=='ip6tables' else 'v4'
args=sys.argv[1:]
if args[:1]==['-w']:args=args[2:]
data['events'].append([family]+args)
item=data[family]; result=0
if args[0]=='-C':
    if family=='v4' and args[1]!='INPUT' and data['fail_checks']:
        data['fail_checks']-=1;result=4
    else:
        present=item['hook'] if args[1]=='INPUT' else item['ssh22'] if args[2:]==['-p','tcp','--dport','22','-j','DROP'] else item['marker']
        if args[2:5]==['-p','tcp','--dport'] and args[5] in ('80','443','18080','18443'):
            present=args[5] in item['web_ports']
        result=0 if item['chain'] and present else 1
elif args[0]=='-N':
    if item['chain']:result=1
    else:item['chain']=True
elif args[0]=='-F':item['marker']=False;item['ssh22']=False;item['web_ports']=[];item['rules']=[]
elif args[0]=='-A':
    item['rules'].append(args[2:])
    if args[2:5]==['-p','tcp','--dport'] and args[5] in ('80','443','18080','18443'):item['web_ports'].append(args[5])
    if args[2:]==['-p','udp','--dport','53','-j','DROP']:item['marker']=True
    if args[2:]==['-p','tcp','--dport','22','-j','DROP']:item['ssh22']=True
elif args[0]=='-I':
    if data['fail_inserts']:
        data['fail_inserts']-=1;result=1
    else:item['hook']=True
else:raise AssertionError(args)
path.write_text(json.dumps(data))
sys.exit(result)
'''
            sleep = r'''
import json,os,pathlib,sys
path=pathlib.Path(os.environ['TEST_FIREWALL']);data=json.loads(path.read_text())
data['ticks']+=1
if data['ticks']==1:
    data['v4']['hook']=False
    if data['scenario']=='clear':
        data['v4']['chain']=False;data['v4']['marker']=False
    if data['scenario']=='retry':data['fail_inserts']=1
    if data['scenario']=='queryerror':data['fail_checks']=1
path.write_text(json.dumps(data))
sys.exit(77 if data['ticks']>=3 else 0)
'''
            for name, body in [('iptables', iptables), ('ip6tables', iptables), ('sleep', sleep)]:
                path=commands/name;path.write_text('#!'+sys.executable+'\n'+body);path.chmod(0o755)
            for name in ['getprop', 'setprop', 'stop', 'start', 'log']:
                body='#!/bin/sh\n'
                if name=='getprop':
                    body+='case "$1" in ro.product.device) echo coconut;; service.adb.tcp.port) echo 5555;; *) echo 1;; esac\n'
                path=commands/name;path.write_text(body);path.chmod(0o755)
            busybox=commands/'busybox'
            busybox.write_text('#!/bin/sh\ncase "$1" in flock) shift; exec 9>&-; exec '+shlex.quote(shutil.which('flock'))+' "$@";; setsid) exit 0;; *) exit 2;; esac\n')
            busybox.chmod(0o755)
            private=root/'private';private.mkdir()
            port=root/'port';port.write_text('0\n')
            script=root/'hook.sh'
            text=(Path(__file__).parents[1]/'android-startup.sh').read_text()
            text=text.replace('/data/adb/magisk/busybox',str(busybox)).replace('/system/bin/sh','/bin/sh')
            text=text.replace('/data/adb/vsmart-server',str(private)).replace('/proc/sys/net/ipv4/ip_unprivileged_port_start',str(port))
            script.write_text(text)
            env={**os.environ,'PATH':str(commands)+':'+os.environ['PATH'],'TEST_FIREWALL':str(state)}
            yield script,env,state,private

    def run_guard(self, script, env):
        result=subprocess.run(['sh',str(script),'guard'],env=env,capture_output=True,text=True,timeout=10)
        self.assertEqual(result.returncode,77,result.stderr)

    def test_repairs_later_missing_jump_without_flushing_intact_rules(self):
        with self.environment() as (script,env,state,_):
            self.run_guard(script,env)
            data=json.loads(state.read_text())
            self.assertTrue(data['v4']['hook'])
            self.assertTrue(data['v6']['hook'])
            self.assertFalse(any(event[1]=='-F' for event in data['events']))
            self.assertEqual(sum(event[:2]==['v4','-I'] for event in data['events']),1)
            self.assertEqual(sum(event[:2]==['v6','-I'] for event in data['events']),0)

    def test_rebuilds_a_later_removed_owned_chain(self):
        with self.environment('clear') as (script,env,state,_):
            self.run_guard(script,env)
            data=json.loads(state.read_text())
            self.assertTrue(data['v4']['marker'] and data['v4']['hook'])
            self.assertFalse(any(event[:2]==['v6','-F'] for event in data['events']))
            self.assertIn(['-s','192.168.50.0/24','-j','RETURN'],data['v4']['rules'])
            for port in ['22','53','80','443','18080','18443','2283','8080','9922','5555']:
                self.assertIn(['-p','tcp','--dport',port,'-j','DROP'],data['v4']['rules'])

    def test_existing_policy_gains_ssh22_restriction_without_flushing(self):
        with self.environment('legacyssh') as (script,env,state,_):
            self.run_guard(script,env)
            data=json.loads(state.read_text())
            self.assertTrue(data['v4']['ssh22'] and data['v6']['ssh22'])
            self.assertFalse(any(event[1]=='-F' for event in data['events']))
            for family in ['v4','v6']:
                added=[event for event in data['events'] if event[:2]==[family,'-A']]
                self.assertEqual(added,[[family,'-A','VSMART_SERVER','-p','tcp','--dport','22','-j','DROP']])

    def test_existing_policy_gains_web_ports_without_flushing(self):
        with self.environment('legacyweb') as (script,env,state,_):
            self.run_guard(script,env)
            data=json.loads(state.read_text())
            self.assertFalse(any(event[1]=='-F' for event in data['events']))
            for family in ['v4','v6']:
                self.assertEqual(data[family]['web_ports'], ['80','443','18080','18443'])

    def test_retries_after_a_transient_jump_insertion_failure(self):
        with self.environment('retry') as (script,env,state,_):
            self.run_guard(script,env)
            data=json.loads(state.read_text())
            self.assertTrue(data['v4']['hook'])
            self.assertEqual(sum(event[:2]==['v4','-I'] for event in data['events']),2)
            self.assertFalse(any(event[1]=='-F' for event in data['events']))

    def test_query_resource_error_retries_without_flushing_an_intact_chain(self):
        with self.environment('queryerror') as (script,env,state,_):
            self.run_guard(script,env)
            data=json.loads(state.read_text())
            self.assertTrue(data['v4']['hook'])
            self.assertFalse(any(event[1]=='-F' for event in data['events']))

    def test_existing_kernel_lock_prevents_a_second_guard(self):
        with self.environment() as (script,env,state,private):
            with (private/'firewall.lock').open('w') as lock:
                fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
                result=subprocess.run(['sh',str(script),'guard'],env=env,capture_output=True,text=True,timeout=10)
                self.assertEqual(result.returncode,1,result.stderr)
                self.assertEqual(json.loads(state.read_text())['events'],[])


if __name__ == '__main__':
    unittest.main()
