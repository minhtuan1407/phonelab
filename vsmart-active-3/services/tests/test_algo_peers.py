from contextlib import redirect_stdout
from io import StringIO
from pathlib import Path
import runpy
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "algo_peers.py"


class AlgoPeerReportTests(unittest.TestCase):
    def report(self, show_all=False):
        self.assertTrue(SCRIPT.is_file(), "The named peer report is missing")
        report = runpy.run_path(str(SCRIPT))["print_peers"]
        with tempfile.TemporaryDirectory() as tmp:
            keys = Path(tmp)
            (keys / "android").write_text("phone-key\n")
            (keys / "vsmart-active-3").write_text("vsmart-key\n")
            (keys / "second-phone").write_text("second-key\n")
            (keys / "mac").write_text("mac-key\n")
            (keys / "ios").write_text("unused-key\n")
            addresses = {"vsmart-key": "10.77.0.12/32", "second-key": "10.77.0.13/32",
                         "mac-key": "10.77.0.6/32", "phone-key": "10.77.0.9/32",
                         "other-key": "10.77.0.20/32", "unused-key": "10.77.0.10/32"}
            seen = {"vsmart-key": 991, "second-key": 0, "mac-key": 819,
                    "phone-key": 820, "other-key": 995, "unused-key": 0}
            output = StringIO()
            with redirect_stdout(output):
                report(keys, addresses, seen, 1000, show_all)
            return output.getvalue()

    def test_recent_names_follow_peer_keys_including_unlabelled_peers(self):
        output = self.report()
        self.assertRegex(output, r"android \(previous device\)\s+10\.77\.0\.9\b")
        self.assertRegex(output, r"Vsmart Active 3\s+10\.77\.0\.12\b")
        self.assertNotIn("Second phone", output)
        self.assertRegex(output, r"Unlabelled\s+10\.77\.0\.20\b")
        self.assertNotIn("10.77.0.6", output)
        self.assertNotIn("10.77.0.10", output)

    def test_all_includes_idle_and_never_seen_profiles(self):
        output = self.report(show_all=True)
        self.assertRegex(output, r"Second phone\s+10\.77\.0\.13\b.*never")
        self.assertRegex(output, r"mac\s+10\.77\.0\.6\b")
        self.assertRegex(output, r"ios\s+10\.77\.0\.10\b.*never")
