#!/usr/bin/env python3
"""Deploy the camera container in Podroid without restarting the phone or VM."""
import argparse
import io
import json
from pathlib import Path
import shlex
import subprocess
import tarfile

ROOT = Path(__file__).resolve().parent
IMAGE = 'homelab/vsmart-camera:1'
DEST = '/srv/homelab/camera'
FORWARD = '/usr/local/bin/podroid-forward'

def check_policy(adb,address):
    def root(script):
        subprocess.run([adb,'-s',address+':5555','shell','-T','su','-c','sh'],
                       input=script.encode(),check=True,timeout=12)
    root('''set -e
test "$(getprop ro.product.device)" = coconut
for tool in iptables ip6tables; do
    "$tool" -w 5 -C INPUT -j VSMART_SERVER
    for port in 80 443 18080 18443; do "$tool" -w 5 -C VSMART_SERVER -p tcp --dport "$port" -j DROP; done
done''')

def main():
    args=argparse.ArgumentParser(description=__doc__)
    args.add_argument('--ssh-config',default=str(Path.home()/'.ssh/vsmart_active3.conf'))
    args.add_argument('--host',default='vsmart-home-server')
    args.add_argument('--adb',default=str(ROOT.parent/'cache/android-tools/platform-tools/adb'))
    args.add_argument('--no-build',action='store_true',help='deploy an already built ARM64 image')
    a=args.parse_args()
    config=ROOT.parent/'secrets/camera/runtime'
    data=json.loads((config/'web.json').read_text())
    check_policy(a.adb,data['address'])
    ssh=['ssh','-o','StrictHostKeyChecking=yes','-o','BatchMode=yes','-F',a.ssh_config,a.host]
    def guest(command,**kwargs):
        return subprocess.run([*ssh,command],check=True,**kwargs)
    def rules():
        output=guest(FORWARD+' list',capture_output=True,text=True,timeout=20).stdout.splitlines()
        parsed={}
        for line in output:
            fields=line.split()
            if len(fields)==3 and fields[0].isdigit() and fields[1].isdigit():
                parsed[int(fields[0]),fields[2].lower()]=int(fields[1])
        return parsed
    requested={p:p for p in (data['httpPort'],data['httpsPort'])}
    saved=rules()
    for phone,vm in requested.items():
        if saved.get((phone,'tcp'),vm)!=vm:
            raise ValueError(f'Existing Podroid rule on port {phone} belongs to another service')
    if not a.no_build:
        subprocess.run(['docker','buildx','build','--platform','linux/arm64','--provenance=false','--load',
                        '-t',IMAGE,str(ROOT/'web')],check=True)
    with subprocess.Popen(['docker','image','save','--platform','linux/arm64',IMAGE],stdout=subprocess.PIPE) as stream:
        try:
            guest('GOMAXPROCS=1 docker image load',stdin=stream.stdout,timeout=180)
        finally:
            stream.stdout.close()
        if stream.wait()!=0:
            raise RuntimeError('Docker image export failed')
    archive=io.BytesIO()
    with tarfile.open(fileobj=archive,mode='w') as tar:
        for name in ('tls.crt','tls.key','bridge.token','web.json'):
            tar.add(config/name,arcname=name,recursive=False)
        tar.add(ROOT/'compose.yaml',arcname='compose.yaml',recursive=False)
    guest('''set -eu
umask 077
cd /srv/homelab
stage=$(mktemp -d .camera-stage.XXXXXX)
trap 'rm -rf "$stage"' EXIT
tar -xf - -C "$stage"
mkdir -p camera/private camera/settings
chown 0:65532 camera/private
chmod 750 camera/private
chown 65532:65532 camera/settings
chmod 700 camera/settings
for name in tls.crt tls.key bridge.token web.json; do
    chown 0:65532 "$stage/$name"
    chmod 440 "$stage/$name"
    mv -f "$stage/$name" "camera/private/$name"
done
mv -f "$stage/compose.yaml" camera/compose.yaml
(cd camera && GOMAXPROCS=1 docker compose up -d --no-build --force-recreate camera)
''',input=archive.getvalue(),timeout=90)
    for phone,vm in requested.items():
        if (phone,'tcp') not in saved:
            guest(shlex.join([FORWARD,'add',str(phone),str(vm),'tcp']),timeout=25)
    actual=rules()
    if any(actual.get((phone,'tcp'))!=vm for phone,vm in requested.items()):
        raise RuntimeError('Podroid has not confirmed both web forwards')
    print('Camera container deployed; both Podroid web forwards are present.')

if __name__=='__main__':
    main()
