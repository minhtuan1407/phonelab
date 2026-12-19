import os
from pathlib import Path
import subprocess
import tempfile
import unittest
ROOT=Path(__file__).resolve().parents[1]

class CameraPortTests(unittest.TestCase):
    def test_rules_scope_ingress_to_the_phone_and_add_only_once(self):
        script=ROOT/'android-web-ports.sh'
        self.assertTrue(script.is_file(), 'Missing Android standard-port adapter')
        with tempfile.TemporaryDirectory() as td:
            d=Path(td)
            stub=d/'iptables'
            stub.write_text("""#!/bin/sh
set -eu
[ "$1" = -w ] && [ "$3" = -t ] && [ "$4" = nat ]
action=$5; shift 5
if [ "$action" = -C ]; then grep -Fxq -- "$*" "$RULES"; exit; fi
[ "$action" = -A ]; echo "$*" >> "$RULES"
""");stub.chmod(0o755)
            rules=d/'rules';rules.touch()
            env={**os.environ,'PATH':str(d)+':'+os.environ['PATH'],'RULES':str(rules)}
            for _ in range(2):subprocess.run(['sh',str(script)],env=env,check=True)
            lines=rules.read_text().splitlines()
            self.assertEqual(len(lines),4)
            for public,internal in [('80','18080'),('443','18443')]:
                self.assertIn(f'PREROUTING -i wlan0 -s 192.168.50.0/24 -d 192.168.50.55/32 -p tcp --dport {public} -j REDIRECT --to-ports {internal}',lines)
                self.assertIn(f'OUTPUT -d 192.168.50.55/32 -p tcp --dport {public} -j REDIRECT --to-ports {internal}',lines)
