"""Offline tests for the supervised return from OverlayFS to the HDD."""

import copy
import hashlib
import importlib.util
import os
from pathlib import Path
import tempfile
import unittest


SOURCE = Path(__file__).resolve().parents[1] / "native/immich-return.py"
SPEC = importlib.util.spec_from_file_location("immich_return", SOURCE)
migration = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(migration)


def meta(n):
    return [n, 1737900000000000123, 1]


class Manifest(unittest.TestCase):
    def setUp(self):
        dirs = ["library", "thumbs", "upload", "profile", "encoded-video", "backups"]
        markers = {d + "/.immich": meta(13) for d in dirs}
        old = {"upload/old": meta(2), "thumbs/orphan": meta(8), **markers}
        new = {"library/aa/new": meta(7), "thumbs/aa": meta(5), **markers}
        backup = "backups/old.sql.gz"
        tag = ".vsmart-internal-id"
        self.trees = {
            "L": dict(files={backup: meta(9), **old}, dirs=list(dirs), other={}, opaque=[]),
            "U": dict(files={tag: meta(33), **new}, dirs=dirs + ["library/aa", "library/empty"],
                      other={backup: "whiteout"}, opaque=["library/aa"]),
            "V": dict(files={tag: meta(33), **old, **new}, dirs=dirs + ["library/aa", "library/empty"],
                      other={}, opaque=[]),
        }
        self.db = {"upload/old": dict(n=2, h="a" * 40), "library/aa/new": dict(n=7, h="b" * 40),
                   "thumbs/aa": dict(kind="preview")}

    def test_exact_delta_includes_untracked_objects_and_empty_directories(self):
        p = migration.plan(self.trees, self.db)
        self.assertEqual(set(p["add"]), {"library/aa/new", "thumbs/aa"})
        self.assertEqual(p["retire"], {"backups/old.sql.gz": meta(9)})
        self.assertEqual(p["mkdir"], ["library/aa", "library/empty"])
        self.assertEqual(p["originals"], {"library/aa/new": "b" * 40})
        self.assertIn("thumbs/orphan", p["final"])
        self.assertNotIn(".vsmart-internal-id", p["final"])
        self.assertNotIn("backups/old.sql.gz", p["final"])
        self.assertEqual(len(p["final"]), 10)

    def test_fail_closed_on_a_missing_or_hidden_source(self):
        for layer, key in [("V", "upload/old"), ("V", "thumbs/orphan"), ("V", "thumbs/aa"),
                           ("L", "library/.immich"), ("U", ".vsmart-internal-id")]:
            t = copy.deepcopy(self.trees)
            del t[layer]["files"][key]
            with self.subTest(layer=layer, key=key), self.assertRaises(ValueError):
                migration.plan(t, self.db)
        for change in [{"opaque": ["upload"]}, {"other": {"upload/old": "whiteout"}},
                       {"other": {}}, {"opaque": ["missing"]}]:
            t = copy.deepcopy(self.trees)
            t["U"].update(change)
            with self.assertRaises(ValueError):
                migration.plan(t, self.db)

    def test_collisions_unsafe_names_and_metadata_mismatch(self):
        for p in ("upload/old", "upload/OLD", "upload/old.", "upload/../bad", "upload//bad",
                  "upload/bad:name", "/absolute", "profile/lpt1.jpg", "thumbs", "upload/é"):
            t = copy.deepcopy(self.trees)
            for letter in "UV":
                t[letter]["files"][p] = meta(2)
            with self.subTest(p=p), self.assertRaises(ValueError):
                migration.plan(t, self.db)
        for change in ([7, 12, 2], [0, 12, 1], meta(8)):
            t = copy.deepcopy(self.trees)
            t["U"]["files"]["library/aa/new"] = change
            with self.assertRaises(ValueError):
                migration.plan(t, self.db)
        self.db["upload/old"]["n"] += 1
        with self.assertRaises(ValueError):
            migration.plan(self.trees, self.db)

    def test_final_check_accounts_for_ntfs_precision_and_retired_file(self):
        p = migration.plan(self.trees, self.db)
        t = copy.deepcopy(self.trees["V"])
        t["files"] = copy.deepcopy(p["final"])
        t["files"]["library/aa/new"][1] -= 23
        migration.check_final(p, t)
        t["files"].update(p["retire"])
        with self.assertRaises(ValueError):
            migration.check_final(p, t)
        del t["files"]["backups/old.sql.gz"]
        t["files"]["library/aa/new"][1] -= 100
        with self.assertRaises(ValueError):
            migration.check_final(p, t)


class PinnedFiles(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.source, self.stage, self.final = [Path(temp.name) / d for d in ("phone", "batch", "disk")]
        for root in (self.source, self.stage, self.final):
            (root / "library").mkdir(parents=True)
        self.path = "library/a"
        self.data = bytes(range(256)) * 16385
        (self.source / self.path).write_bytes(self.data)
        self.info = meta(len(self.data))
        os.utime(self.source / self.path, ns=(self.info[1], self.info[1]))
        self.sha = hashlib.sha256(self.data).hexdigest()
        self.db = hashlib.sha1(self.data).hexdigest()
        self.calls = []

    def tick(self, count):
        self.calls.append(count)

    def transfer(self):
        return migration.transfer(self.source, self.path, self.info, self.tick,
                                  expected_sha1=self.db, expected_sha256=self.sha,
                                  target=self.stage)

    def test_exclusive_copy_readback_and_reversible_publish(self):
        self.assertEqual(self.transfer(), self.sha)
        self.assertEqual(sum(self.calls), len(self.data))
        self.assertGreater(len(self.calls), 4)
        self.assertEqual(migration.transfer(self.stage, self.path, self.info, self.tick,
                                            expected_sha256=self.sha), self.sha)
        with self.assertRaises(FileExistsError):
            self.transfer()
        migration.move_new(self.stage, self.final, self.path, self.info)
        self.assertEqual((self.final / self.path).read_bytes(), self.data)
        migration.move_new(self.final, self.stage, self.path, self.info)
        self.assertEqual((self.source / self.path).read_bytes(), self.data)

    def test_failed_guard_keeps_source_and_does_not_publish(self):
        def interrupt(n):
            if n:
                raise RuntimeError
        with self.assertRaises(RuntimeError):
            migration.transfer(self.source, self.path, self.info, interrupt,
                               expected_sha256=self.sha, target=self.stage)
        self.assertFalse((self.final / self.path).exists())
        self.assertEqual((self.source / self.path).read_bytes(), self.data)

    def test_changed_hash_time_and_destination_refused(self):
        for kw in (dict(expected_sha256="0" * 64), dict(expected_sha1="0" * 40)):
            with self.assertRaises(ValueError):
                migration.transfer(self.source, self.path, self.info, self.tick, **kw)
        self.transfer()
        existing = self.final / self.path
        existing.write_bytes(b"keep")
        with self.assertRaises(FileExistsError):
            migration.move_new(self.stage, self.final, self.path, self.info)
        self.assertEqual(existing.read_bytes(), b"keep")
        (self.source / self.path).touch()
        with self.assertRaises(ValueError):
            migration.transfer(self.source, self.path, self.info, self.tick)

    def test_no_link_traversal_or_overwriting(self):
        (self.stage / "library").rmdir()
        (self.stage / "library").symlink_to(self.final / "library")
        with self.assertRaises((ValueError, OSError)):
            self.transfer()
        self.assertFalse((self.final / self.path).exists())
        (self.source / "library/link").symlink_to(self.source / self.path)
        with self.assertRaises((ValueError, OSError)):
            migration.transfer(self.source, "library/link", self.info, self.tick)
        with self.assertRaises(ValueError):
            migration.transfer(self.source, "../disk/library/a", self.info, self.tick)
