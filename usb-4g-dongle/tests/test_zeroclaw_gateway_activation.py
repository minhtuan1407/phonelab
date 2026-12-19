"""Exercise the installed activation shell with private files and local process fixtures."""

import fcntl
import http.server
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest


SOURCE = Path(__file__).resolve().parents[1] / "zeroclaw"
FIELD = "ZEROCLAW_providers__models__custom__telnyx__"
SCOPED = "ltg_sk_fixture_only"


class ActivationTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.etc = self.root / "etc/zeroclaw"
        self.lib = self.root / "usr/local/lib/zeroclaw"
        self.run = self.root / "run"
        self.proc = self.root / "proc"
        self.bin = self.root / "bin"
        for directory in (
            self.etc,
            self.lib,
            self.run,
            self.proc,
            self.bin,
            self.root / "usr/local/bin",
        ):
            directory.mkdir(parents=True, mode=0o700)
        self.marker = self.etc / "gateway.active"
        self.staged = self.etc / "gateway.env"
        self.status = self.etc / "gateway-setup.status"
        self.actions = self.root / "actions"
        self.actions.touch()
        self.private(
            self.etc / "telnyx.env", FIELD + "api_key=fixture-account-private\n"
        )
        self.execfile(self.bin / "id", "#!/bin/sh\nprintf '0\\n'\n")
        self.execfile(
            self.bin / "stat",
            '#!/bin/sh\nif [ "$2" = \'%u:%a\' ]; then exec /usr/bin/stat -c \'0:%a\' "$3"; fi\nexec /usr/bin/stat "$@"\n',
        )
        self.execfile(self.bin / "sleep", "#!/bin/sh\nexit 0\n")
        # The appliance has BusyBox od and /dev/urandom, with no openssl CLI.
        self.execfile(self.bin / "openssl", "#!/bin/sh\nexit 127\n")
        self.execfile(
            self.lib / "zeroclaw-gateway",
            self.python("""
import sys
args=sys.argv[1:]
assert args in (["-budget-usd","20"], ["-check"]), "unknown route"
record("gateway "+" ".join(args))
code=int(read("provider") or 0)
if read("unbound") and args==["-budget-usd","20"]:sys.exit(1)
if code==0 and args==["-budget-usd","20"]:
    scoped=root/"etc/zeroclaw/gateway.env"
    scoped.write_text(field+"api_key=ltg_sk_fixture_only\\n")
    scoped.chmod(0o600)
sys.exit(code)
"""),
        )
        self.execfile(
            self.root / "usr/local/bin/zeroclaw",
            self.python("""
import json,os,sys,time,tomllib
cfg=Path(sys.argv[sys.argv.index("--config-dir")+1])
if str(cfg)=="/var/lib/zeroclaw":
    role=sys.argv[sys.argv.index("--agent")+1]
    assert Path.cwd()==root/"var/lib/zeroclaw/agents"/role/"workspace"
    assert os.environ["ZEROCLAW_channels__telegram__home__enabled"]=="false"
    assert os.environ[field+"api_key"] in {"fixture-account-private","ltg_sk_fixture_only"}
    assert "api_key" not in " ".join(sys.argv)
    (root/"cli-ready").write_text(json.dumps([os.environ[field+"uri"],os.environ[field+"model"],role,sys.argv[-1]]))
    if (root/"hold-cli").exists():sys.stdin.readline()
    sys.exit(0)
settings=tomllib.loads((cfg/"config.toml").read_text())
agent=settings["agents"]["probe"]
workspace=Path(agent["workspace"]["path"])
assert cfg.is_relative_to(root/"run") and workspace.is_relative_to(root/"run")
assert cfg.stat().st_mode&0o077==0
assert settings["risk_profiles"]["readonly"]["allowed_tools"]==["file_read"]
assert settings["mcp"]["enabled"] is False
assert settings["memory"]["auto_save"] is False
assert os.environ[field+"api_key"]=="ltg_sk_fixture_only"
assert os.environ[field+"uri"]=="https://llm.telnyx.com/v1"
assert os.environ[field+"model"]=="GLM-5.3"
assert os.environ["ZEROCLAW_channels__telegram__home__enabled"]=="false"
assert "TELEGRAM_ZEROCLAW_TOKEN" not in os.environ
assert "OPENAI_API_KEY" not in os.environ
assert not any("fixture-account-private" in x or "ltg_sk_fixture_only" in x for x in sys.argv)
secret=(workspace/"gateway-proof.txt").read_text().strip()
assert len(secret)==48 and secret not in " ".join(sys.argv) and secret not in str(os.environ)
assert "file_read" in sys.argv[-1] and "gateway-proof.txt" in sys.argv[-1]
assert sys.argv[sys.argv.index("--model")+1]=="GLM-5.3"
record("native")
if read("hold-probe"):
    (root/"probe-ready").touch()
    for _ in range(400):
        if not (root/"hold-probe").exists():break
        time.sleep(0.01)
if read("native")=="wrong": print("wrong-value")
elif read("native")=="outage": print("provider is temporarily unavailable",file=sys.stderr);sys.exit(1)
elif read("native")=="limited": print("provider rate limit reached",file=sys.stderr);sys.exit(1)
elif read("diagnostic"): print(read("diagnostic"),file=sys.stderr);sys.exit(1)
else: print(secret)
"""),
        )
        self.execfile(
            self.bin / "rc-service",
            self.python("""
import sys,time
assert sys.argv[1]=="zeroclaw-telegram"
record("service "+sys.argv[2])
if sys.argv[2]=="restart":
    if read("restart")=="fail": sys.exit(1)
    if read("hold-restart"):
        (root/"restart-ready").touch()
        for _ in range(400):
            if not (root/"hold-restart").exists():break
            time.sleep(0.01)
    proc=root/"proc"
    for name in ("100","101"):(proc/name).mkdir(exist_ok=True)
    for n,target in (("100","/sbin/supervise-daemon"),("101",str(root/"usr/local/bin/zeroclaw"))):
        f=proc/n/"exe"
        f.unlink(missing_ok=True);f.symlink_to(target)
    (proc/"100/cmdline").write_bytes(b"supervise-daemon\\0zeroclaw-telegram\\0--start\\0")
    if not read("bare"):
        (proc/"102").mkdir(exist_ok=True)
        (proc/"102/exe").unlink(missing_ok=True)
        (proc/"102/exe").symlink_to(str(root/"usr/local/bin/zeroclaw-private-telegram"))
        (proc/"102/status").write_text("PPid:\\t100\\n")
        (proc/"101/status").write_text("PPid:\\t102\\n")
    else:(proc/"101/status").write_text("PPid:\\t100\\n")
    (proc/"101/cmdline").write_bytes(os.fsencode(str(root/"usr/local/bin/zeroclaw"))+b"\\0--config-dir\\0/var/lib/zeroclaw-telegram\\0channel\\0start\\0")
    model="wrong" if read("restart")=="wrong" else "GLM-5.3"
    uri="https://llm.telnyx.com/v1"
    relay=read("relay-url") or "http://127.0.0.1:45987"
    (proc/"101/environ").write_bytes((field+"uri="+uri+"\\0"+field+"model="+model+"\\0"+field+"api_key=ltg_sk_fixture_only\\0ZEROCLAW_channels__telegram__home__api_base_url="+relay+"\\0").encode())
elif sys.argv[2]=="status" and read("service")=="stopped":sys.exit(3)
"""),
        )
        self.install("model-env.sh", self.etc)
        self.script = self.install("activate-gateway", self.lib)
        self.chat = self.install("zeroclaw-chat", self.lib)
        for role in ("telnyx", "orchestrator", "analyst", "dev", "scribe"):
            (self.root / "var/lib/zeroclaw/agents" / role / "workspace").mkdir(
                parents=True
            )

    def python(self, body):
        return (
            f"#!{sys.executable}\nimport os\nfrom pathlib import Path\n"
            f"root=Path({str(self.root)!r})\nfield={FIELD!r}\n"
            "def read(n):\n p=root/n\n return p.read_text().strip() if p.exists() else ''\n"
            "def record(s):\n with (root/'actions').open('a') as f: print(s,file=f)\n"
            + body
        )

    @staticmethod
    def execfile(path, data):
        path.write_text(data)
        path.chmod(0o700)

    @staticmethod
    def private(path, data):
        path.write_text(data)
        path.chmod(0o600)

    def install(self, name, destination):
        script = (SOURCE / name).read_text()
        for prefix in (
            "/usr/local/lib/zeroclaw",
            "/usr/local/bin/zeroclaw",
            "/etc/zeroclaw",
            "/run/zeroclaw",
            "/proc/",
            "/var/lib/zeroclaw/agents/",
        ):
            script = script.replace(prefix, str(self.root) + prefix)
        script = script.replace(
            "/usr/sbin:/usr/bin:/sbin:/bin",
            str(self.bin) + ":/usr/sbin:/usr/bin:/sbin:/bin",
        )
        path = destination / name
        self.execfile(path, script)
        return path

    def execute(self, mode="--once", timeout=8):
        result = subprocess.run(
            ["/bin/sh", "-x", str(self.script), mode],
            capture_output=True,
            text=True,
            timeout=timeout,
            env={
                "PATH": str(self.bin) + ":" + os.defpath,
                "OPENAI_API_KEY": "fixture-account-private",
                "TELEGRAM_ZEROCLAW_TOKEN": "fixture-bot-private",
            },
        )
        for value in (SCOPED, "fixture-account-private", "fixture-bot-private"):
            self.assertNotIn(value, result.stdout + result.stderr)
            if self.status.exists():
                self.assertNotIn(value, self.status.read_text())
        return result

    def test_success_proves_reads_and_checks_supervised_gateway_process(self):
        result = self.execute()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.marker.read_bytes(), b"")
        self.assertEqual(self.marker.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.status.stat().st_mode & 0o777, 0o600)
        self.assertIn("active", self.status.read_text())
        actions = self.actions.read_text()
        self.assertEqual(actions.count("native"), 1)
        self.assertIn("service restart", actions)
        self.assertEqual(self.execute().returncode, 0)
        self.assertEqual(self.actions.read_text().count("service restart"), 1)
        self.assertEqual(self.actions.read_text().count("native"), 1)
        self.assertFalse(list(self.run.glob("zeroclaw-gateway-probe.*")))

    def spawn(self, script, *args):
        p = subprocess.Popen(
            ["/bin/sh", str(script), *args],
            env={"PATH": str(self.bin) + ":" + os.defpath},
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )

        def cleanup():
            if p.poll() is None:
                p.kill()
            p.communicate()

        self.addCleanup(cleanup)
        return p

    def wait_file(self, name):
        path = self.root / name
        for _ in range(300):
            if path.exists():
                return path
            time.sleep(0.01)
        self.fail(f"timed out waiting for {name}")

    def test_cli_opened_during_probe_defers_cutover_until_its_native_process_exits(
        self,
    ):
        (self.root / "hold-probe").write_text("yes")
        switching = self.spawn(self.script, "--once")
        self.wait_file("probe-ready")
        (self.root / "hold-cli").touch()
        session = self.spawn(self.chat, "--role", "analyst", "-m", "original prompt")
        started = self.wait_file("cli-ready")
        self.assertEqual(
            json.loads(started.read_text()),
            [
                "https://api.telnyx.com/v2/ai/openai",
                "zai-org/GLM-5.3",
                "analyst",
                "original prompt",
            ],
        )
        (self.root / "hold-probe").unlink()
        switching.wait(timeout=3)
        self.assertEqual(switching.returncode, 75)
        self.assertIn("waiting_for_cli", self.status.read_text())
        self.assertFalse(self.marker.exists())
        self.assertIsNone(session.poll())
        self.assertNotIn("service restart", self.actions.read_text())
        self.assertEqual(self.execute().returncode, 75)
        self.assertEqual(self.actions.read_text().count("native"), 1)
        session.stdin.write("\n")
        session.stdin.flush()
        session.wait(timeout=3)
        self.assertEqual(session.returncode, 0)
        (self.root / "hold-cli").unlink()
        self.assertEqual(self.execute().returncode, 0)
        for role in ("telnyx", "orchestrator", "analyst", "dev", "scribe"):
            running = self.spawn(self.chat, "--role", role, "-m", "same arguments")
            self.assertEqual(running.wait(timeout=3), 0)
            self.assertEqual(
                json.loads(started.read_text()),
                ["https://llm.telnyx.com/v1", "GLM-5.3", role, "same arguments"],
            )

    def test_cli_waits_only_during_marker_and_telegram_commit(self):
        (self.root / "hold-restart").write_text("yes")
        switching = self.spawn(self.script, "--once")
        self.wait_file("restart-ready")
        session = self.spawn(self.chat, "-m", "after commit")
        time.sleep(0.12)
        self.assertFalse((self.root / "cli-ready").exists())
        (self.root / "hold-restart").unlink()
        self.assertEqual(switching.wait(timeout=4), 0)
        self.assertEqual(session.wait(timeout=3), 0)
        self.assertIn("Waiting", session.stderr.readline())
        self.assertEqual(
            json.loads((self.root / "cli-ready").read_text()),
            ["https://llm.telnyx.com/v1", "GLM-5.3", "telnyx", "after commit"],
        )

    def test_legacy_native_direct_cli_defers_and_other_instances_are_ignored(self):
        legacy = self.proc / "333"
        legacy.mkdir()
        exe = str(self.root / "usr/local/bin/zeroclaw")
        (legacy / "exe").symlink_to(exe)

        def args(*values):
            (legacy / "cmdline").write_bytes(
                ("\0".join([exe, *values]) + "\0").encode()
            )

        args("--config-dir", "/var/lib/zeroclaw", "agent", "--agent", "dev")
        for u in (
            "",
            FIELD + "uri=\0",
            FIELD + "uri=https://api.telnyx.com/v2/ai/openai\0",
        ):
            (legacy / "environ").write_bytes(
                ("UNRELATED_SECRET=fixture-account-private\0" + u).encode()
            )
            self.assertEqual(self.execute().returncode, 75)
            self.assertIn("waiting_for_cli", self.status.read_text())
            self.assertFalse(self.marker.exists())
        args(
            "--log-level",
            "warn",
            "--config-dir=/var/lib/zeroclaw",
            "agent",
            "--agent",
            "dev",
        )
        self.assertEqual(self.execute().returncode, 75)
        args(
            "agent",
            "--agent",
            "dev",
            "-m",
            "message\n--config-dir=/different",
            "--config-dir",
            "/var/lib/zeroclaw/",
        )
        self.assertEqual(self.execute().returncode, 75)
        args(
            "--config-dir",
            "/var/lib/zeroclaw-telegram",
            "agent",
            "--agent",
            "other",
            "-m",
            "message\n--config-dir=/var/lib/zeroclaw",
        )
        for pid, arguments in [
            ("334", ["--config-dir", "/var/lib/zeroclaw", "channel", "start"]),
            (
                "335",
                ["--config-dir", "/var/lib/zeroclaw", "agent", "--agent", "telnyx"],
            ),
        ]:
            process = self.proc / pid
            process.mkdir()
            (process / "exe").symlink_to(exe)
            (process / "cmdline").write_bytes(
                ("\0".join([exe, *arguments]) + "\0").encode()
            )
            (process / "environ").write_bytes(
                (FIELD + "uri=https://llm.telnyx.com/v1\0").encode()
                if pid == "335"
                else b""
            )
        self.assertEqual(self.execute().returncode, 0)

    def test_native_provider_error_classification(self):
        for text, expected in (
            ("HTTP 500", 75),
            ("HTTP 408", 75),
            ("HTTP 425", 75),
            ("HTTP/1.1 599", 75),
            ("HTTP 403 Forbidden. Try again.", 1),
            (
                "The selected model provider returned a server error. Try again or choose another provider.",
                75,
            ),
            (
                "Cannot reach the selected model provider. Check network access or choose another provider.",
                75,
            ),
            ("The provider is unavailable. Try again.", 75),
            ("The selected model is unavailable. Check the configured model name.", 1),
        ):
            with self.subTest(diagnostic=text):
                (self.root / "diagnostic").write_text(text)
                self.assertEqual(self.execute().returncode, expected)
                self.assertFalse(self.marker.exists())

    def test_public_or_unsupervised_telegram_cannot_be_marked_active(self):
        for label, relay, bare in (
            ("bare", "http://127.0.0.1:40401", True),
            ("public", "https://api.telegram.org", False),
            ("outside", "http://127.0.0.1:65536", False),
            ("suffix", "http://127.0.0.1:80/other", False),
        ):
            with self.subTest(label=label):
                (self.root / "bare").write_text("yes" if bare else "")
                (self.root / "relay-url").write_text(relay)
                self.assertEqual(self.execute().returncode, 75)
                self.assertIn("waiting_for_telegram", self.status.read_text())
                self.assertTrue(self.marker.exists())

    def test_transient_provider_failure_and_permanent_denial_leave_direct_runtime(self):
        for code, want in ((75, 75), (1, 1)):
            (self.root / "provider").write_text(str(code))
            result = self.execute()
            self.assertEqual(result.returncode, want, result.stderr)
            self.assertFalse(self.marker.exists())
            self.assertNotIn("service ", self.actions.read_text())
            self.assertNotIn("native", self.actions.read_text())

    def test_wrong_response_and_model_outage_preserve_telegram(self):
        self.private(self.staged, FIELD + "api_key=" + SCOPED + "\n")
        for mode, code in (("wrong", 1), ("outage", 75), ("limited", 75)):
            (self.root / "native").write_text(mode)
            result = self.execute()
            self.assertEqual(result.returncode, code, result.stderr)
            self.assertFalse(self.marker.exists())
            self.assertNotIn("service ", self.actions.read_text())
            self.assertIn("-budget-usd 20", self.actions.read_text())
        self.assertFalse(list(self.run.glob("zeroclaw-gateway-probe.*")))

    def test_restart_failure_keeps_marker_then_recovers_without_another_inference(self):
        (self.root / "restart").write_text("fail")
        result = self.execute()
        self.assertEqual(result.returncode, 75, result.stderr)
        self.assertTrue(self.marker.exists())
        self.assertIn("service stop", self.actions.read_text())
        (self.root / "restart").unlink()
        self.assertEqual(self.execute().returncode, 0)
        self.assertEqual(self.actions.read_text().count("native"), 1)

    def test_wrong_live_model_is_stopped_even_with_successful_openrc_status(self):
        (self.root / "restart").write_text("wrong")
        self.assertEqual(self.execute().returncode, 75)
        self.assertTrue(self.marker.exists())
        self.assertIn("service stop", self.actions.read_text())
        self.assertNotIn(" active", self.status.read_text())

    def test_lock_protects_concurrent_activation(self):
        with (self.run / "zeroclaw-gateway-setup.lock").open("w") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assertEqual(self.execute().returncode, 75)
            self.assertEqual(self.actions.read_text(), "")

    def test_wait_process_exits_on_permanent_failure(self):
        (self.root / "provider").write_text("1")
        self.assertEqual(self.execute("--wait").returncode, 1)
        self.assertEqual(
            self.actions.read_text().splitlines(), ["gateway -budget-usd 20"]
        )

    def test_short_entropy_read_cannot_reach_candidate_or_mark_active(self):
        self.execfile(self.bin / "od", "#!/bin/sh\nprintf ' 00 01\\n'\n")
        self.assertEqual(self.execute().returncode, 1)
        self.assertFalse(self.marker.exists())
        self.assertNotIn("native", self.actions.read_text())

    def test_wait_retries_after_one_hour_without_holding_the_lock(self):
        (self.root / "provider").write_text("75")
        self.execfile(
            self.bin / "sleep",
            self.python("""
import fcntl,sys
if sys.argv[1]=="3600":
    assert "waiting_for_gateway" in (root/"etc/zeroclaw/gateway-setup.status").read_text()
    with (root/"run/zeroclaw-gateway-setup.lock").open("w") as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
    (root/"provider").write_text("0")
    record("hourly retry")
"""),
        )
        result = self.execute("--wait")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.actions.read_text().count("gateway -budget-usd 20"), 2)
        self.assertIn("hourly retry", self.actions.read_text())

    def test_openrc_reports_finished_one_shot_after_worker_exits(self):
        self.private(self.marker, "")
        self.private(self.status, "2026-11-18T00:00:00Z active\n")
        service = self.install("zeroclaw-gateway-setup.openrc", self.etc)
        result = subprocess.run(
            [
                "/bin/sh",
                "-c",
                """
          einfo() { printf '%s\\n' "$*"; }
          service_started() { return 0; }
          service_crashed() { return 0; }
          default_status() { return 32; }
          . "$1"
          status
        """,
                "sh",
                str(service),
            ],
            capture_output=True,
            text=True,
        )
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_model_valid_unbound_key_cannot_activate(self):
        self.private(self.staged, FIELD + "api_key=" + SCOPED + "\n")
        (self.root / "unbound").write_text("yes")
        self.assertEqual(self.execute().returncode, 1)
        self.assertFalse(self.marker.exists())
        self.assertEqual(
            self.actions.read_text().splitlines(), ["gateway -budget-usd 20"]
        )

    def test_verifies_the_private_telegram_wrapper_chain(self):
        (self.root / "wrapper").write_text("yes")
        result = self.execute()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("active", self.status.read_text())

    def test_stock_arm64_calls_file_read_through_an_isolated_loopback_provider(self):
        emu = shutil.which("qemu-aarch64-static")
        stock = SOURCE.parent / "cache/zeroclaw-20261117/zeroclaw"
        if not emu or not stock.is_file():
            self.skipTest("local stock ARM64 executable and QEMU are optional")
        calls = []
        first_messages = []
        wire_status = 200

        class Provider(http.server.BaseHTTPRequestHandler):
            def log_message(self, *unused):
                pass

            def do_POST(handler):
                request = json.loads(
                    handler.rfile.read(int(handler.headers["Content-Length"]))
                )
                if (
                    handler.path != "/v1/chat/completions"
                    or handler.headers.get("Authorization") != "Bearer " + SCOPED
                    or request["model"] != "GLM-5.3"
                ):
                    handler.send_error(400)
                    return
                if wire_status != 200:
                    problem = json.dumps(
                        {
                            "error": {
                                "message": "fixture request rejected",
                                "code": "fixture",
                            }
                        }
                    ).encode()
                    handler.send_response(wire_status)
                    handler.send_header("Content-Type", "application/json")
                    handler.send_header("Content-Length", str(len(problem)))
                    handler.end_headers()
                    handler.wfile.write(problem)
                    return
                outputs = [
                    m["content"] for m in request["messages"] if m["role"] == "tool"
                ]
                if outputs:
                    match = re.search(r"\b[0-9a-f]{48}\b", json.dumps(outputs))
                    if not match:
                        handler.send_error(400)
                        return
                    if any(match.group(0) in message for message in first_messages):
                        handler.send_error(400)
                        return
                    calls.append("read")
                    message = {"role": "assistant", "content": match.group(0)}
                    finish = "stop"
                else:
                    if not any(
                        t["function"]["name"] == "file_read"
                        for t in request.get("tools", [])
                    ):
                        handler.send_error(400)
                        return
                    calls.append("request")
                    first_messages.append(json.dumps(request["messages"]))
                    arguments = json.dumps({"path": "gateway-proof.txt"})
                    message = {
                        "role": "assistant",
                        "content": None,
                        "tool_calls": [
                            {
                                "id": "call_read",
                                "type": "function",
                                "function": {
                                    "name": "file_read",
                                    "arguments": arguments,
                                },
                            }
                        ],
                    }
                    finish = "tool_calls"
                if request.get("stream"):
                    if "tool_calls" in message:
                        message["tool_calls"][0]["index"] = 0
                    body = (
                        "data: "
                        + json.dumps(
                            {
                                "id": "fixture",
                                "object": "chat.completion.chunk",
                                "model": "GLM-5.3",
                                "choices": [
                                    {
                                        "index": 0,
                                        "delta": message,
                                        "finish_reason": None,
                                    }
                                ],
                            }
                        )
                        + "\n\n"
                        + "data: "
                        + json.dumps(
                            {
                                "choices": [
                                    {"index": 0, "delta": {}, "finish_reason": finish}
                                ]
                            }
                        )
                        + "\n\ndata: [DONE]\n\n"
                    ).encode()
                    mime = "text/event-stream"
                else:
                    body = json.dumps(
                        {
                            "id": "fixture",
                            "object": "chat.completion",
                            "created": 1,
                            "model": "GLM-5.3",
                            "choices": [
                                {
                                    "index": 0,
                                    "message": message,
                                    "finish_reason": finish,
                                }
                            ],
                            "usage": {
                                "prompt_tokens": 15,
                                "completion_tokens": 8,
                                "total_tokens": 23,
                            },
                        }
                    ).encode()
                    mime = "application/json"
                handler.send_response(200)
                handler.send_header("Content-Type", mime)
                handler.send_header("Content-Length", str(len(body)))
                handler.end_headers()
                handler.wfile.write(body)

        with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Provider) as server:
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                local = "http://127.0.0.1:" + str(server.server_address[1]) + "/v1"
                for path in (self.script, self.bin / "rc-service"):
                    path.write_text(
                        path.read_text().replace("https://llm.telnyx.com/v1", local)
                    )
                self.execfile(
                    self.root / "usr/local/bin/zeroclaw",
                    "#!/bin/sh\nexec "
                    + shlex.quote(emu)
                    + " "
                    + shlex.quote(str(stock))
                    + ' "$@"\n',
                )
                for wire_status, expected in (
                    (500, 75),
                    (408, 75),
                    (425, 75),
                    (403, 1),
                ):
                    with self.subTest(stock_http=wire_status):
                        result = self.execute(timeout=65)
                        self.assertEqual(
                            result.returncode, expected, (result.stdout, result.stderr)
                        )
                        self.assertFalse(self.marker.exists())
                wire_status = 200
                result = self.execute(timeout=65)
                self.assertEqual(
                    result.returncode, 0, (result.stdout, result.stderr, calls)
                )
                self.assertEqual(calls, ["request", "read"])
            finally:
                server.shutdown()
                thread.join()


if __name__ == "__main__":
    unittest.main()
