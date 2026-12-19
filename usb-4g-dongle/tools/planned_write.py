"""Limit Firehose programming to pinned files and their exact sector ranges.

Completion records describe host transmission only. Callers must additionally
require device acknowledgements and independently hash full device readbacks.
The transport's zero-length packet after each data chunk is intentional.
"""

from dataclasses import dataclass
import hashlib
import os
from pathlib import Path
import re
import stat

from .readonly_firehose import ReadOnlyUSB


@dataclass(frozen=True)
class ImageWrite:
    path: Path
    start_sector: int
    sha256: str


def _identity(info):
    return (info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns)


class PlannedWriteUSB(ReadOnlyUSB):
    def __setattr__(self, name, value):
        if name.startswith("_"):
            object.__setattr__(self, name, value)
        else:
            super().__setattr__(name, value)

    def __init__(self, transport, images, *, sector_limit, sector_size=512, physical_partition=0):
        super().__init__(transport, sector_limit, sector_size, physical_partition)
        self._images = []
        self._failed = False
        self._closed = False
        self._pending = None
        self._needs_zlp = False
        self._offset = 0
        try:
            for image in images:
                path = Path(image.path)
                if not isinstance(image.start_sector, int) or image.start_sector < 0:
                    raise ValueError("Invalid approved start sector")
                if not re.fullmatch(r"[0-9a-f]{64}", image.sha256):
                    raise ValueError("An approved SHA-256 digest is required")
                fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
                source = os.fdopen(fd, "rb")
                entry = {"image": image, "path": path, "source": source, "done": False}
                self._images.append(entry)
                before = os.fstat(fd)
                size = before.st_size
                if not stat.S_ISREG(before.st_mode) or not size or size % sector_size:
                    raise ValueError("Approved images must be nonempty sector-aligned regular files")
                count = size // sector_size
                if image.start_sector + count > sector_limit:
                    raise ValueError("Approved image exceeds measured storage")
                digest = hashlib.file_digest(source, "sha256").hexdigest()
                if digest != image.sha256 or _identity(before) != _identity(os.fstat(fd)):
                    raise ValueError("Approved image hash or identity changed")
                if _identity(before) != _identity(path.stat(follow_symlinks=False)):
                    raise ValueError("Approved image path changed")
                entry.update(identity=_identity(before), sectors=count, size=size)
                source.seek(0)
            if not self._images:
                raise ValueError("At least one approved image is required")
            previous_end = 0
            for entry in sorted(self._images, key=lambda item: item["image"].start_sector):
                start = entry["image"].start_sector
                if start < previous_end:
                    raise ValueError("Approved image ranges overlap")
                previous_end = start + entry["sectors"]
        except BaseException:
            self.close()
            raise

    def _unchanged(self, entry):
        if (_identity(os.fstat(entry["source"].fileno())) != entry["identity"] or
                _identity(entry["path"].stat(follow_symlinks=False)) != entry["identity"]):
            raise PermissionError("Approved image changed")

    def _forward(self, packet, pktsize):
        if not self._transport.write(packet, pktsize=pktsize):
            raise OSError("Firehose USB write failed")
        return True

    def write(self, packet, pktsize=None):
        if self._failed or self._closed:
            raise PermissionError("Programming session is closed or failed")
        try:
            if self._pending is not None:
                entry = self._pending
                self._unchanged(entry)
                raw = packet.encode("utf-8") if isinstance(packet, str) else bytes(packet)
                if self._needs_zlp:
                    if raw:
                        raise PermissionError("Expected the data chunk's USB terminator")
                    result = self._forward(packet, pktsize)
                    self._needs_zlp = False
                    if self._offset == entry["size"]:
                        entry["done"] = True
                        self._pending = None
                    return result
                if not raw or len(raw) > 16384 or len(raw) % self.sector_size:
                    raise PermissionError("Invalid firmware data chunk")
                if self._offset + len(raw) > entry["size"]:
                    raise PermissionError("Firmware data exceeds the approved image")
                expected = entry["source"].read(len(raw))
                if raw != expected:
                    raise PermissionError("Firmware bytes differ from the approved image")
                result = self._forward(packet, pktsize)
                self._offset += len(raw)
                self._needs_zlp = True
                return result

            command = self._command(packet)
            if command.tag != "program":
                result = super().write(packet, pktsize=pktsize)
                if not result:
                    raise OSError("Firehose USB command failed")
                return result
            allowed = {"SECTOR_SIZE_IN_BYTES", "physical_partition_number", "start_sector", "num_partition_sectors"}
            if set(command.attrib) != allowed:
                raise PermissionError("Unreviewed programming attributes")
            size = self._integer(command, "SECTOR_SIZE_IN_BYTES")
            lun = self._integer(command, "physical_partition_number")
            start = self._integer(command, "start_sector")
            count = self._integer(command, "num_partition_sectors")
            if size != self.sector_size or lun != self.physical_partition:
                raise PermissionError("Unapproved programming geometry")
            entry = next((item for item in self._images if not item["done"] and
                          item["image"].start_sector == start and item["sectors"] == count), None)
            if entry is None:
                raise PermissionError("Programming range is not in the approved plan")
            self._unchanged(entry)
            result = self._forward(packet, pktsize)
            self._pending = entry
            self._offset = 0
            return result
        except BaseException:
            self._failed = True
            raise

    def finish(self):
        if self._closed or self._failed or self._pending or not all(item["done"] for item in self._images):
            raise PermissionError("Programming transmission is incomplete")
        return [{"start_sector": item["image"].start_sector, "sectors": item["sectors"],
                 "sha256": item["image"].sha256} for item in self._images]

    def close(self):
        for entry in self._images:
            entry["source"].close()
        self._closed = True
