"""Date selection for the manual Windows recovery sender. No server access."""
import importlib.util
from pathlib import Path
import unittest


path = Path(__file__).resolve().parents[1] / "immich_recovery_dates.py"
spec = importlib.util.spec_from_file_location("immich_recovery_dates", path)
policy = importlib.util.module_from_spec(spec)
spec.loader.exec_module(policy)


class RecoveryDates(unittest.TestCase):
    def test_unknown_never_uses_recovery_time(self):
        for kind in ("first", "sparse", "extra"):
            with self.subTest(kind=kind), self.assertRaises(ValueError):
                policy.upload_timestamp(kind, "", "639013536000000000")

    def test_preserved_windows_time_uses_vietnam_date_for_comparison_only(self):
        for kind in ("first", "sparse"):
            self.assertEqual(
                policy.upload_timestamp(kind, "2025-01-02", "638713476001239999"),
                "2025-01-01T17:00:00.123Z",
            )

    def test_no_synthetic_noon_when_dates_disagree(self):
        with self.assertRaises(ValueError):
            policy.upload_timestamp("first", "2025-01-01", "638713476001239999")

    def test_derivative_needs_independent_evidence_even_if_day_matches(self):
        with self.assertRaises(ValueError):
            policy.upload_timestamp("extra", "2025-01-02", "638713476001239999")

    def test_independent_time_survives_missing_or_different_folder_day(self):
        for day in ("", "2025-01-02"):
            self.assertEqual(
                policy.upload_timestamp(
                    "extra", day, "639013536000000000",
                    capture="2025-01-01T19:11:22+07:00",
                ),
                "2025-01-01T12:11:22.000Z",
            )

    def test_invalid_capture_never_falls_back_to_mtime(self):
        for capture in ("", "2025-01-02", "2025-01-02T01:00:00", "unknown",
                        "2025-01-02T00:00:00+07:60", "2025-01-02T00:00:00-00:00"):
            with self.subTest(capture=capture), self.assertRaises(ValueError):
                policy.upload_timestamp("first", "2025-01-02", "638713476001239999", capture=capture)

    def test_original_offset_does_not_come_from_the_host(self):
        self.assertEqual(
            policy.upload_timestamp("extra", "", "", capture="2020-02-29T23:00:00.038-05:00"),
            "2020-03-01T04:00:00.038Z",
        )

    def test_missing_evidence_and_malformed_receipts(self):
        for kind, day, ticks in (
            ("other", "2025-01-02", "638713476001239999"),
            ("first", "20250102", "638713476001239999"),
            ("first", "2025-02-30", "638713476001239999"),
            ("first", "2025-01-02", "-1"),
            ("first", "2025-01-02", "9" * 25),
            ("sparse", "2025-01-02", ""),
        ):
            with self.subTest(kind=kind, day=day, ticks=ticks), self.assertRaises(ValueError):
                policy.upload_timestamp(kind, day, ticks)
