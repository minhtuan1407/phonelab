#!/usr/bin/env python3
"""Build and sign the capture helper on a Linux x86-64 workstation."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import os
from pathlib import Path
import secrets
import shutil
import subprocess
import tempfile
import urllib.request
from zipfile import ZipFile, ZIP_DEFLATED

ROOT = Path(__file__).resolve().parent
CACHE = ROOT.parent / "cache/camera-build"
DL = CACHE / "downloads"
PRIVATE = ROOT.parent / "secrets/camera-signing"
DEPS = {
    "jdk.tar.gz": ("https://corretto.aws/downloads/resources/17.0.21.1.2/amazon-corretto-17.0.21.1.2-linux-x64.tar.gz", "d8a350b5988f58e6186ddc1db584af170e9d56862816d4a578e9570d85307e2c"),
    "platform.zip": ("https://dl.google.com/android/repository/platform-35_r02.zip", "0988cacad01b38a18a47bac14a0695f246bc76c1b06c0eeb8eb0dc825ab0c8e0"),
    "tools.zip": ("https://dl.google.com/android/repository/build-tools_r35_linux.zip", "bd3a4966912eb8b30ed0d00b0cda6b6543b949d5ffe00bea54c04c81e1561d88"),
    "tflite.aar": ("https://repo.maven.apache.org/maven2/org/tensorflow/tensorflow-lite/2.14.0/tensorflow-lite-2.14.0.aar", "709db81fbfba461b1ed27e9c1e83817c2d7cc60469074eaa36c88fb8dbea4886"),
    "tflite-api.aar": ("https://repo.maven.apache.org/maven2/org/tensorflow/tensorflow-lite-api/2.14.0/tensorflow-lite-api-2.14.0.aar", "1d1ffffe9d15969882c856249a3018ccd2199319e195a63b7b58699fc8cb836f"),
    "person.tflite": ("https://storage.googleapis.com/download.tensorflow.org/models/tflite/task_library/object_detection/android/lite-model_ssd_mobilenet_v1_1_metadata_2.tflite", "cbdecd08b44c5dea3821f77c5468e2936ecfbf43cde0795a2729fdb43401e58b"),
}
PORTRAIT = ("https://raw.githubusercontent.com/tensorflow/tensorflow/master/tensorflow/examples/label_image/data/grace_hopper.jpg", "a8ca6d734765703b09728ab47fe59f473d93ae3967fc24c7c0288c3c7adb7130")

def fetch(spec):
    name, (url, expected) = spec
    final = DL / name
    if not final.exists():
        with tempfile.NamedTemporaryFile(dir=DL, delete=False) as tmp:
            try:
                with urllib.request.urlopen(url, timeout=90) as response:
                    shutil.copyfileobj(response, tmp)
            except BaseException:
                Path(tmp.name).unlink(missing_ok=True)
                raise
        temporary = Path(tmp.name)
    else:
        temporary = final
    with temporary.open("rb") as stream:
        valid = hashlib.file_digest(stream, "sha256").hexdigest() == expected
    if not valid:
        if temporary != final:
            temporary.unlink()
        raise ValueError("Checksum mismatch for " + name)
    if temporary != final:
        temporary.replace(final)

def prepare(probe):
    DL.mkdir(parents=True, exist_ok=True)
    sources = dict(DEPS)
    if probe:
        sources["positive.jpg"] = PORTRAIT
    with ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(fetch, sources.items()))
    for archive, name in (("jdk.tar.gz", "jdk"), ("platform.zip", "platform"), ("tools.zip", "tools")):
        if (CACHE / name).is_dir():
            continue
        with tempfile.TemporaryDirectory(dir=CACHE) as tmp:
            if archive.endswith(".zip"):
                subprocess.run(["unzip", "-q", DL / archive, "-d", tmp], check=True)
            else:
                subprocess.run(["tar", "xf", DL / archive, "-C", tmp], check=True)
            root, = [p for p in Path(tmp).iterdir() if p.is_dir() and p.name != "__MACOSX"]
            root.rename(CACHE / name)

def run(command, env):
    subprocess.run([str(v) for v in command], env=env, check=True)

def key(env):
    PRIVATE.mkdir(mode=0o700, parents=True, exist_ok=True)
    password = PRIVATE / "passphrase"
    store = PRIVATE / "signing.p12"
    if store.exists() and not password.is_file():
        raise RuntimeError("Restore the signing passphrase from the private backup")
    if not password.exists():
        with password.open("x") as stream:
            stream.write(secrets.token_urlsafe(36))
    env["VSMART_SIGNING_PASS"] = password.read_text().strip()
    if not store.exists():
        run(["keytool", "-genkeypair", "-keystore", store, "-storepass:env", "VSMART_SIGNING_PASS", "-alias", "camera",
             "-keyalg", "RSA", "-keysize", "3072", "-validity", "7000", "-dname", "CN=Homelab camera"], env)
    return store

def build(probe):
    os.umask(0o077)
    prepare(probe)
    env = dict(os.environ, JAVA_HOME=str(CACHE / "jdk"))
    env["PATH"] = str(CACHE / "jdk/bin") + os.pathsep + env["PATH"]
    tools = CACHE / "tools"
    platform = CACHE / "platform/android.jar"
    store = key(env)
    with tempfile.TemporaryDirectory(dir=CACHE) as tmp:
        scratch = Path(tmp)
        jars = []
        for name in ("tflite", "tflite-api"):
            jar = scratch / (name + ".jar")
            with ZipFile(DL / (name + ".aar")) as lib:
                jar.write_bytes(lib.read("classes.jar"))
            jars.append(jar)
        production = ROOT / "android/src"
        for check in ([False, True] if probe else [False]):
            target = ROOT / ("android/probe" if check else "android")
            work = scratch / ("test" if check else "app")
            assets, classes, dex = (work / n for n in ("assets", "classes", "dex"))
            for folder in (assets, classes, dex):
                folder.mkdir(parents=True)
            if check:
                shutil.copyfile(DL / "positive.jpg", assets / "portrait.jpg")
                classpath = [scratch / "app/classes.jar"] + jars
                src = [target / "DetectorProof.java"]
            else:
                shutil.copyfile(DL / "person.tflite", assets / "person.tflite")
                classpath = jars
                src = sorted(production.rglob("*.java"))
            run(["javac", "-encoding", "UTF-8", "-source", "8", "-target", "8", "-bootclasspath", os.pathsep.join(map(str, (platform, tools / "core-lambda-stubs.jar"))),
                 "-classpath", os.pathsep.join(map(str, classpath)), "-d", classes, *src], env)
            appjar = work / "classes.jar"
            run(["jar", "cf", appjar, "-C", classes, "."], env)
            d8 = [tools / "d8", "--min-api", "29", "--lib", platform, "--output", dex]
            if check:
                run([*d8, "--classpath", classpath[0], appjar], env)
            else:
                run([*d8, appjar, *jars], env)
            apk = work / "unsigned.apk"
            run([tools / "aapt", "package", "-f", "-M", target / "AndroidManifest.xml", "-I", platform,
                 "-A", assets, "-0", "tflite", "-F", apk], env)
            with ZipFile(apk, "a", compression=ZIP_DEFLATED) as app:
                app.write(dex / "classes.dex", "classes.dex")
                if not check:
                    with ZipFile(DL / "tflite.aar") as lib:
                        name = "arm64-v8a/libtensorflowlite_jni.so"
                        app.writestr("lib/" + name, lib.read("jni/" + name))
            aligned = work / "aligned.apk"
            run([tools / "zipalign", "-f", "4", apk, aligned], env)
            out = CACHE / ("camera-proof.apk" if check else "camera.apk")
            signed = work / "signed.apk"
            run([tools / "apksigner", "sign", "--ks", store, "--ks-pass", "env:VSMART_SIGNING_PASS",
                 "--v4-signing-enabled", "false", "--out", signed, aligned], env)
            run([tools / "apksigner", "verify", signed], env)
            signed.replace(out)
            print("Built", out)

if __name__ == "__main__":
    args = argparse.ArgumentParser(description=__doc__)
    args.add_argument("--probe", action="store_true", help="also build the separate model verification APK")
    build(args.parse_args().probe)
