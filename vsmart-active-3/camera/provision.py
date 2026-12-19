#!/usr/bin/env python3
"""Provision private login and TLS material without revealing credentials."""
import argparse
from datetime import datetime, timedelta, timezone
from pathlib import Path
import hashlib
import ipaddress
import json
import os
import re
import secrets
import subprocess
import tempfile
from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.x509.oid import ExtendedKeyUsageOID, NameOID

ROOT = Path(__file__).resolve().parent
ITERATIONS = 210000
DEFAULT_DNS_NAME = "camera.lab.example.org"
PRIVATE_NETWORKS = tuple(map(ipaddress.IPv4Network, ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))
DNS_NAME = re.compile(r"(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?",
                      re.IGNORECASE | re.ASCII)

def private_ipv4(value):
    address = ipaddress.IPv4Address(value)
    if not any(address in network for network in PRIVATE_NETWORKS):
        raise ValueError("Expected a private IPv4 camera address")
    return address

def private_write(path, data):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        tmp.write(data)
        tmp.flush()
        os.fsync(tmp.fileno())
    os.replace(tmp.name, path)

def write_json(path, data):
    private_write(path, (json.dumps(data, indent=2) + '\n').encode())

def keyfile(path):
    if path.is_file():
        return serialization.load_pem_private_key(path.read_bytes(), password=None)
    key = ec.generate_private_key(ec.SECP256R1())
    private_write(path, key.private_bytes(serialization.Encoding.PEM,
            serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
    return key

def issue(root, folder, ip, dns_name, vpn_ip=None):
    pem = serialization.Encoding.PEM
    now = datetime.now(timezone.utc)
    ca_file, ca_keyfile = root / "camera-ca.crt", root / "ca.key"
    if ca_file.exists() and not ca_keyfile.exists():
        raise ValueError("Restore the private camera CA key before reissuing certificates")
    ca_key = keyfile(ca_keyfile)
    if ca_file.exists():
        ca = x509.load_pem_x509_certificate(ca_file.read_bytes())
        if ca.public_key().public_numbers() != ca_key.public_key().public_numbers():
            raise ValueError("Saved CA and key do not match")
    else:
        name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "Vsmart home camera CA")])
        ca = (x509.CertificateBuilder().subject_name(name).issuer_name(name).public_key(ca_key.public_key())
              .serial_number(x509.random_serial_number()).not_valid_before(now-timedelta(days=1))
              .not_valid_after(now+timedelta(days=3650)).add_extension(x509.BasicConstraints(ca=True,path_length=0),True)
              .add_extension(x509.KeyUsage(False,False,False,False,False,True,True,False,False),True)
              .add_extension(x509.SubjectKeyIdentifier.from_public_key(ca_key.public_key()),False)
              .sign(ca_key, hashes.SHA256()))
        private_write(ca_file, ca.public_bytes(pem))
    server = keyfile(folder / "tls.key")
    certfile = folder / "tls.crt"
    names = [x509.IPAddress(ip)]
    if vpn_ip is not None and vpn_ip != ip:
        names.append(x509.IPAddress(vpn_ip))
    if dns_name:
        names.append(x509.DNSName(dns_name))
    if certfile.exists():
        cert = x509.load_pem_x509_certificate(certfile.read_bytes())
        sans = cert.extensions.get_extension_for_class(x509.SubjectAlternativeName).value
        if (set(sans) == set(names)
                and cert.public_key().public_numbers() == server.public_key().public_numbers()
                and cert.not_valid_after.replace(tzinfo=timezone.utc) > now+timedelta(days=30)):
            cert.verify_directly_issued_by(ca)
            return
    name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, str(ip))])
    cert = (x509.CertificateBuilder().subject_name(name).issuer_name(ca.subject).public_key(server.public_key())
            .serial_number(x509.random_serial_number()).not_valid_before(now-timedelta(days=1))
            .not_valid_after(now+timedelta(days=365)).add_extension(x509.BasicConstraints(ca=False,path_length=None),True)
            .add_extension(x509.KeyUsage(True,False,False,False,False,False,False,False,False),True)
            .add_extension(x509.SubjectAlternativeName(names),False)
            .add_extension(x509.ExtendedKeyUsage([ExtendedKeyUsageOID.SERVER_AUTH]),False)
            .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(ca_key.public_key()),False)
            .sign(ca_key, hashes.SHA256()))
    private_write(certfile, cert.public_bytes(pem))

def set_viewers(cfg, login, old):
    """Replace the shared viewer in either the native or legacy runtime config."""
    if "viewer" in login or not login["viewers"]:
        raise ValueError("Use a single nonempty viewers list")
    existing = {v["username"]: v["salt"] for v in old.get("viewers", [])}
    names = {cfg["username"]}
    viewers = []
    for account in login["viewers"]:
        name = account["username"]
        if (not name or name != name.strip() or len(name.encode()) > 128
                or name in names or not account["password"]):
            raise ValueError("Invalid or duplicate camera viewer")
        names.add(name)
        salt = bytes.fromhex(existing[name]) if name in existing else secrets.token_bytes(24)
        digest = hashlib.pbkdf2_hmac("sha256", account["password"].encode(), salt, cfg["iterations"])
        viewers.append({"username": name, "salt": salt.hex(), "passwordHash": digest.hex()})
    for field in ("viewerUsername", "viewerSalt", "viewerPasswordHash"):
        cfg.pop(field, None)
    cfg["viewers"] = viewers

def prepare(root, address, token, dns_name=DEFAULT_DNS_NAME, vpn_address=None):
    ip = private_ipv4(address)
    if not re.fullmatch('[0-9a-f]{64}', token):
        raise ValueError("Expected a paired Android capture helper")
    if dns_name:
        if len(dns_name) > 253 or not DNS_NAME.fullmatch(dns_name):
            raise ValueError("Invalid camera DNS name")
        dns_name = dns_name.lower()
    private = root / "runtime"
    login_file, cfg_file = root / "login.json", private / "web.json"
    if cfg_file.exists() and not login_file.exists():
        raise ValueError("Restore login.json before provisioning the existing camera")
    old = json.loads(cfg_file.read_text()) if cfg_file.exists() else {}
    if vpn_address is None:
        vpn_address = old.get("vpnAddress", "")
    vpn_ip = private_ipv4(vpn_address) if vpn_address else None
    root.mkdir(mode=0o700, parents=True, exist_ok=True)
    private.mkdir(mode=0o700, exist_ok=True)
    login = json.loads(login_file.read_text()) if login_file.exists() else {
        role: {"username": name, "password": secrets.token_urlsafe(15)}
        for role, name in (("admin", "admin"), ("viewer", "user"))}
    login["url"] = "https://" + (dns_name or str(ip))
    issue(root, private, ip, dns_name, vpn_ip)
    write_json(login_file, login)
    card = f"Home camera\n\n{login['url']}/\n"
    if dns_name:
        card += f"IP address  https://{ip}/\n"
    if "viewers" in login:
        card += "Use your individual viewer account.\n"
    else:
        viewer = login["viewer"]
        card += f"\nUsername  {viewer['username']}\nPassword  {viewer['password']}\n"
    private_write(root / "family-login.txt", card.encode())
    cfg = {"address":str(ip), "listenAddress":"0.0.0.0", "httpPort":18080, "httpsPort":18443,
           "iterations":ITERATIONS, "cert":"/run/camera/tls.crt", "key":"/run/camera/tls.key",
           "settingsFile":"/var/lib/camera/settings.json", "bridgeAddress":"10.0.2.2:18765",
           "bridgeTokenFile":"/run/camera/bridge.token"}
    if dns_name:
        cfg["dnsName"] = dns_name
    if vpn_ip is not None:
        cfg["vpnAddress"] = str(vpn_ip)
    cfg["deviceAccess"] = (root / "device-access.json").is_file()
    for role, user, salt_field, hash_field in (("admin","username","salt","passwordHash"),
                                               ("viewer","viewerUsername","viewerSalt","viewerPasswordHash")):
        if role == "viewer" and "viewers" in login:
            set_viewers(cfg, login, old)
            continue
        salt = bytes.fromhex(old[salt_field]) if salt_field in old else secrets.token_bytes(24)
        cfg[user] = login[role]["username"]
        cfg[salt_field] = salt.hex()
        cfg[hash_field] = hashlib.pbkdf2_hmac("sha256",login[role]["password"].encode(),salt,ITERATIONS).hex()
    write_json(cfg_file, cfg)
    private_write(private / "bridge.token", (token+'\n').encode())
    return private

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--address', default='192.168.50.55')
    parser.add_argument('--vpn-address', help='VPN IPv4 address for HTTPS (omit to keep the saved value, empty to remove)')
    parser.add_argument('--dns-name', default=DEFAULT_DNS_NAME, help='Camera DNS name (empty for IP-only access)')
    parser.add_argument('--adb', default=str(ROOT.parent/'cache/android-tools/platform-tools/adb'))
    args = parser.parse_args()
    adb = [args.adb, '-s', args.address+':5555']
    if subprocess.check_output(adb+['shell','getprop','ro.product.device'],timeout=6).strip() != b'coconut':
        raise ValueError("Unexpected Android device")
    token = subprocess.check_output(adb+['exec-out','su','-c',
        'cat /data/user_de/0/net.homelab.vsmartcamera/files/bridge.token'],timeout=8).decode().strip()
    root = ROOT.parent/'secrets/camera'
    prepare(root,args.address,token,args.dns_name,args.vpn_address)
    print("Private deployment files and account details are ready in",root)

if __name__ == "__main__":
    main()
