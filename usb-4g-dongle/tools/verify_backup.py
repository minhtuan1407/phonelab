#!/usr/bin/env python3
"""Independently check two raw storage reads without modifying either image."""

import argparse
import hashlib
import json
from pathlib import Path
import struct
import zlib


def _read_at(stream, offset, count):
    stream.seek(offset)
    data = stream.read(count)
    if len(data) != count:
        raise ValueError("Image is truncated")
    return data


def _hash_region(stream, offset, count):
    stream.seek(offset)
    digest = hashlib.sha256()
    while count:
        block = stream.read(min(count, 4 * 1024 * 1024))
        if not block:
            raise ValueError("Unexpected end of image")
        digest.update(block)
        count -= len(block)
    return digest.hexdigest()


def _header(stream, lba, sectors, sector_size):
    raw = _read_at(stream, lba * sector_size, sector_size)
    fields = struct.unpack_from('<8sIIIIQQQQ16sQIII', raw)
    signature, revision, size, crc, reserved, current, alternate, first, last, guid, array_lba, count, entry_size, array_crc = fields
    if signature != b'EFI PART':
        raise ValueError("Invalid GPT signature")
    if revision != 0x10000 or not 92 <= size <= sector_size or reserved:
        raise ValueError("Invalid GPT header layout")
    checked = bytearray(raw[:size])
    checked[16:20] = b'\0' * 4
    if zlib.crc32(checked) != crc:
        raise ValueError("GPT header CRC mismatch")
    if current != lba or alternate != (sectors - 1 if lba == 1 else 1):
        raise ValueError("GPT header location mismatch")
    if not 2 <= first <= last < sectors - 1:
        raise ValueError("Invalid GPT usable range")
    if entry_size < 128 or entry_size % 128 or count < 1:
        raise ValueError("Invalid GPT partition entry layout")
    array_bytes = count * entry_size
    if array_bytes > 16 * 1024 * 1024:
        raise ValueError("GPT partition array is too large")
    array_sectors = (array_bytes + sector_size - 1) // sector_size
    if lba == 1:
        valid_array = 2 <= array_lba and array_lba + array_sectors <= first
    else:
        valid_array = last < array_lba and array_lba + array_sectors <= lba
    if not valid_array:
        raise ValueError("GPT partition array is outside metadata bounds")
    entries = _read_at(stream, array_lba * sector_size, array_bytes)
    if zlib.crc32(entries) != array_crc:
        raise ValueError("GPT partition array CRC mismatch")
    return {'first': first, 'last': last, 'guid': guid, 'count': count,
            'entry_size': entry_size, 'entries': entries}


def _partitions(stream, sectors, sector_size):
    primary = _header(stream, 1, sectors, sector_size)
    backup = _header(stream, sectors - 1, sectors, sector_size)
    if primary != backup:
        raise ValueError("Primary and backup GPT metadata differ")
    result = []
    identifiers = set()
    for pos in range(0, len(primary['entries']), primary['entry_size']):
        entry = primary['entries'][pos:pos + primary['entry_size']]
        if entry[:16] == b'\0' * 16:
            continue
        identifier = entry[16:32]
        if identifier == b'\0' * 16 or identifier in identifiers:
            raise ValueError("Invalid or duplicate partition identifier")
        identifiers.add(identifier)
        first, last = struct.unpack_from('<QQ', entry, 32)
        if not primary['first'] <= first <= last <= primary['last']:
            raise ValueError("Partition is outside the usable range")
        try:
            name = entry[56:128].decode('utf-16-le').split('\0', 1)[0]
        except UnicodeError as error:
            raise ValueError("Invalid GPT partition name") from error
        result.append({'name': name, 'first_lba': first, 'last_lba': last,
                       'offset': first * sector_size, 'bytes': (last - first + 1) * sector_size})
    ordered = sorted(result, key=lambda part: part['first_lba'])
    for previous, current in zip(ordered, ordered[1:]):
        if previous['last_lba'] >= current['first_lba']:
            raise ValueError("Partition ranges overlap")
    if not result:
        raise ValueError("GPT has no allocated partitions")
    return result


def verify_pair(first, second, *, expected_bytes, sector_size=512, gpt=True):
    """Check file identity, measured length, both GPTs, ranges and full hashes.

    The reader's record must establish that these are separate device reads.
    Matching files alone cannot prove their acquisition provenance.
    """
    if sector_size not in (512, 4096) or expected_bytes < 4 * sector_size or expected_bytes % sector_size:
        raise ValueError("Invalid expected storage geometry")
    paths = [Path(first), Path(second)]
    if not all(path.is_file() for path in paths):
        raise ValueError("Backups must be regular image files")
    before = [path.stat() for path in paths]
    if (before[0].st_dev, before[0].st_ino) == (before[1].st_dev, before[1].st_ino):
        raise ValueError("Independent reads cannot use the same file")
    if any(state.st_size != expected_bytes for state in before):
        raise ValueError("Backup file size does not match measured storage length")
    sectors = expected_bytes // sector_size
    hashes, tables = [], []
    for path in paths:
        with path.open('rb') as stream:
            tables.append(_partitions(stream, sectors, sector_size) if gpt else [])
            hashes.append(_hash_region(stream, 0, expected_bytes))
    if hashes[0] != hashes[1] or tables[0] != tables[1]:
        raise ValueError("Independent storage reads differ")
    with paths[0].open('rb') as stream:
        for part in tables[0]:
            part['sha256'] = _hash_region(stream, part['offset'], part['bytes'])
    for path, original in zip(paths, before):
        current = path.stat()
        if (current.st_ino, current.st_dev, current.st_size, current.st_mtime_ns, current.st_ctime_ns) != (
                original.st_ino, original.st_dev, original.st_size, original.st_mtime_ns, original.st_ctime_ns):
            raise ValueError("Backup changed during verification")
    return {'verified': True, 'gpt_verified': gpt, 'bytes': expected_bytes, 'sector_size': sector_size,
            'sha256': hashes[0], 'images': [str(path) for path in paths], 'partitions': tables[0]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('first', type=Path)
    parser.add_argument('second', type=Path)
    parser.add_argument('--expected-bytes', type=int, required=True,
                        help='Exact capacity reported by the device reader')
    parser.add_argument('--sector-size', type=int, default=512, choices=[512, 4096])
    parser.add_argument('--raw-region', action='store_true',
                        help='Verify an eMMC hardware boot region without a GPT claim; do not use for the user area')
    args = parser.parse_args()
    try:
        result = verify_pair(args.first, args.second, expected_bytes=args.expected_bytes,
                             sector_size=args.sector_size, gpt=not args.raw_region)
    except (ValueError, OSError) as error:
        parser.exit(1, f'Backup verification failed: {error}\n')
    print(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
