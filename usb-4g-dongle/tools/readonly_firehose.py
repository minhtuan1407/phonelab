"""Filter host Firehose commands while backing up storage.

Wrap the USB transport after Sahara finishes the reviewed RAM-loader upload.
This constrains commands from the host. It cannot verify a loader's internal
behavior and does not replace choosing a compatible, trusted programmer.
"""

import re
import xml.etree.ElementTree as ET


class ReadOnlyUSB:
    """Forward reads and admit only bounded read-only Firehose XML writes."""

    def __init__(self, transport, sector_limit=None, sector_size=512, physical_partition=0):
        if sector_size not in (512, 4096):
            raise ValueError("Unsupported logical sector size")
        if sector_limit is not None and sector_limit <= 0:
            raise ValueError("Invalid storage geometry")
        if physical_partition not in (0, 1, 2):
            raise ValueError("Unsupported eMMC physical partition")
        object.__setattr__(self, "_transport", transport)
        object.__setattr__(self, "sector_limit", sector_limit)
        object.__setattr__(self, "sector_size", sector_size)
        object.__setattr__(self, "physical_partition", physical_partition)

    def __getattr__(self, name):
        return getattr(self._transport, name)

    def __setattr__(self, name, value):
        if name in {"_transport", "sector_limit", "sector_size", "physical_partition"}:
            object.__setattr__(self, name, value)
        else:
            setattr(self._transport, name, value)

    @staticmethod
    def _integer(element, name):
        value = element.get(name, "")
        if not re.fullmatch(r"[0-9]+", value):
            raise PermissionError("Backup reads require literal nonnegative integers")
        try:
            return int(value)
        except ValueError as error:
            raise PermissionError("Invalid backup read integer") from error

    @staticmethod
    def _command(packet):
        try:
            raw = packet.encode("utf-8") if isinstance(packet, str) else bytes(packet)
        except (TypeError, ValueError, UnicodeError) as error:
            raise PermissionError("Firehose backup commands must be XML") from error
        if not raw or len(raw) > 16384 or b"<!DOCTYPE" in raw.upper() or b"<!ENTITY" in raw.upper():
            raise PermissionError("Invalid Firehose backup XML")
        try:
            root = ET.fromstring(raw)
        except (ET.ParseError, ValueError) as error:
            raise PermissionError("Malformed Firehose backup XML") from error
        if root.tag != "data" or len(root) != 1 or (root.text or "").strip():
            raise PermissionError("Expected exactly one Firehose backup command")
        command = root[0]
        if len(command) or (command.text or "").strip() or (command.tail or "").strip():
            raise PermissionError("Nested commands and binary payloads are forbidden")
        return command

    def write(self, packet, pktsize=None):
        command = self._command(packet)
        if command.tag not in {"configure", "getstorageinfo", "nop", "read"}:
            raise PermissionError("Command is forbidden during storage backup")
        if command.tag == "read":
            if self.sector_limit is None:
                raise PermissionError("Measure storage geometry before reading sectors")
            size = self._integer(command, "SECTOR_SIZE_IN_BYTES")
            lun = self._integer(command, "physical_partition_number")
            start = self._integer(command, "start_sector")
            count = self._integer(command, "num_partition_sectors")
            if size != self.sector_size or lun != self.physical_partition or count == 0:
                raise PermissionError("Read does not match the approved storage geometry")
            if start + count > self.sector_limit:
                raise PermissionError("Read exceeds measured storage geometry")
        return self._transport.write(packet, pktsize=pktsize)
