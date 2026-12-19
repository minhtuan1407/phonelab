import hashlib
import io
from pathlib import Path
import struct
import tarfile
import tempfile
import unittest

from tools.alpine_root import RootArtifact, inspect_rootfs, extract_rootfs


class AlpineRootTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)

    def archive(self, machine=183, extra=()):
        path = self.base / 'root.tar.gz'
        elf = bytearray(64)
        elf[:6] = b'\x7fELF\x02\x01'
        struct.pack_into('<H', elf, 18, machine)
        with tarfile.open(path, 'w:gz') as archive:
            for name, data in [('etc/alpine-release', b'3.24.4\n'), ('bin/busybox', bytes(elf)), *extra]:
                item = tarfile.TarInfo(name)
                if isinstance(data, tuple):
                    item.type, item.linkname = data
                    archive.addfile(item)
                else:
                    item.size, item.mode = len(data), 0o755
                    archive.addfile(item, io.BytesIO(data))
        data = path.read_bytes()
        return path, RootArtifact('3.24.4', 'aarch64', len(data), hashlib.sha256(data).hexdigest())

    def test_matching_archive_extracts_only_into_new_owned_target(self):
        path, artifact = self.archive(extra=[('bin/sh', (tarfile.SYMTYPE, '/bin/busybox'))])
        target = self.base / 'new-root'
        proof = extract_rootfs(path, target, artifact)
        self.assertEqual((target / 'etc/alpine-release').read_text(), '3.24.4\n')
        self.assertEqual((target / 'bin/sh').readlink(), Path('/bin/busybox'))
        self.assertEqual(proof['architecture'], 'aarch64')

    def test_hash_or_length_mismatch_refuses_before_target_creation(self):
        path, good = self.archive()
        for bad in (RootArtifact(good.version, good.architecture, good.size + 1, good.sha256),
                    RootArtifact(good.version, good.architecture, good.size, '0' * 64)):
            with self.assertRaises(ValueError):
                extract_rootfs(path, self.base / 'never-created', bad)
            self.assertFalse((self.base / 'never-created').exists())

    def test_another_cpu_architecture_cannot_be_staged(self):
        path, artifact = self.archive(machine=62)
        with self.assertRaises(ValueError):
            inspect_rootfs(path, artifact)

    def test_archive_paths_cannot_escape_the_root(self):
        for name in ('../escape', '/absolute', 'etc/../../escape'):
            path, artifact = self.archive(extra=[(name, b'bad')])
            with self.assertRaises(ValueError):
                extract_rootfs(path, self.base / 'new-root', artifact)
            self.assertFalse((self.base / 'new-root').exists())

    def test_symlink_parent_cannot_redirect_archive_writes(self):
        outside = self.base / 'outside'
        outside.mkdir()
        path, artifact = self.archive(extra=[('escape', (tarfile.SYMTYPE, str(outside))), ('escape/created', b'bad')])
        with self.assertRaises(ValueError):
            extract_rootfs(path, self.base / 'new-root', artifact)
        self.assertFalse((outside / 'created').exists())

    def test_existing_user_data_or_symlink_target_is_preserved(self):
        path, artifact = self.archive()
        target = self.base / 'user-data'
        target.mkdir()
        (target / 'keep').write_text('existing')
        with self.assertRaises(ValueError):
            extract_rootfs(path, target, artifact)
        self.assertEqual((target / 'keep').read_text(), 'existing')
        link = self.base / 'link'
        link.symlink_to(target, target_is_directory=True)
        with self.assertRaises(ValueError):
            extract_rootfs(path, link, artifact)
