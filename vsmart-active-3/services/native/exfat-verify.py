"""Read-only cross-check for this pool's enrolled exFAT layout.

Run offline after fsck.exfat -n. Compare every claimed cluster with the
on-disk bitmap including orphan allocations. Never print directory names.
"""
from functools import lru_cache
import os
import re
import stat
import struct
import sys


CLUSTER = 131072
COUNT = 3815384
BITMAP_SIZE = COUNT // 8
EOC = 0xfffffff8


def require(ok):
    if not ok:
        raise ValueError("Unexpected exFAT metadata")


def verify(read_at):
    def read(offset, size):
        data = read_at(offset, size)
        require(len(data) == size)
        return data

    header = read(0, 512)
    require(header[3:11] == b"EXFAT   " and header[510:] == b"\x55\xaa")
    # Fail closed on a replacement, dirty volume or changed geometry.
    require(struct.unpack_from("<QQIIIIIIHHBBB", header, 64) == (
        2048, 976771120, 2048, 30720, 32768, COUNT, 7, 0x6b2251af, 0x100, 0, 9, 8, 1))
    backup = read(12 * 512, 512)
    require(header[:106] + header[108:112] + header[113:] ==
            backup[:106] + backup[108:112] + backup[113:])

    @lru_cache(maxsize=64)
    def fat_page(index):
        return read(1048576 + index * 4096, 4096)

    seen = bytearray(BITMAP_SIZE)
    def claim(start, count, contiguous=False):
        # Each cluster may have exactly one owner. This also bounds cycles.
        k = start
        while True:
            require(2 <= k < COUNT + 2)
            byte, bit = divmod(k - 2, 8)
            require(not seen[byte] & (1 << bit))
            seen[byte] |= 1 << bit
            yield k
            if count is not None:
                count -= 1
            if contiguous:
                if count == 0:
                    return
                k += 1
            else:
                k, = struct.unpack_from("<I", fat_page(k // 1024), k % 1024 * 4)
                if k >= EOC:
                    require(count in (0, None))
                    return
                require(count != 0)

    def offset(k):
        return 16777216 + (k - 2) * CLUSTER

    def records(chain):
        for k in chain:
            for page in range(0, CLUSTER, 4096):
                block = read(offset(k) + page, 4096)
                for pos in range(0, len(block), 32):
                    item = block[pos:pos+32]
                    if not item[0]:
                        return
                    yield item

    def directory(start, count, contiguous, depth):
        nonlocal bitmap, upcase
        require(depth <= 64)
        chain = []
        for k in claim(start, count, contiguous):
            require(len(chain) < 256 * 1024**2 // CLUSTER)
            chain.append(k)
        stream = records(chain)
        for record in stream:
            kind = record[0]
            if not kind & 0x80:
                continue
            if depth == 0 and kind == 0x83:
                continue
            if depth == 0 and kind in (0x81, 0x82):
                first, size = struct.unpack_from("<IQ", record, 20)
                if kind == 0x81:
                    require(bitmap is None and record[1] == 0 and size == BITMAP_SIZE)
                    bitmap = b"".join(read(offset(k), CLUSTER)
                                      for k in claim(first, (size + CLUSTER - 1) // CLUSTER))[:size]
                else:
                    require(not upcase and 0 < size <= CLUSTER)
                    list(claim(first, 1))
                    upcase = True
                continue
            require(kind == 0x85 and 2 <= record[1] <= 18)
            parts = [next(stream, None) for _ in range(record[1])]
            require(all(parts) and parts[0][0] == 0xc0 and all(x[0] == 0xc1 for x in parts[1:]))
            checksum = 0
            for b in record[:2] + record[4:] + b"".join(parts):
                checksum = (((checksum >> 1) | (checksum << 15)) + b) & 0xffff
            require(checksum == int.from_bytes(record[2:4], "little"))
            info = parts[0]
            first, size = struct.unpack_from("<IQ", info, 20)
            valid, = struct.unpack_from("<Q", info, 8)
            require(info[1] in (1, 3) and 0 < info[3] <= 255 and
                    (info[3] + 14) // 15 == len(parts) - 1 and valid <= size <= COUNT * CLUSTER)
            contiguous_file = bool(info[1] & 2)
            length = (size + CLUSTER - 1) // CLUSTER
            if record[4] & 16:
                require(size and size == valid and size % CLUSTER == 0)
                directory(first, length, contiguous_file, depth + 1)
            elif length:
                for _ in claim(first, length, contiguous_file):
                    pass
            else:
                require(first == 0 and not contiguous_file)

    bitmap = None
    upcase = False
    directory(7, None, False, 0)
    require(upcase and bitmap == seen)


def main():
    require(len(sys.argv) == 2 and re.fullmatch(r"/dev/block/sd[a-z]1", sys.argv[1]))
    fd = os.open(sys.argv[1], os.O_RDONLY | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC)
    try:
        require(stat.S_ISBLK(os.fstat(fd).st_mode))
        verify(lambda off, n: os.pread(fd, n, off))
    finally:
        os.close(fd)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, RecursionError, struct.error) as error:
        print(f"exFAT allocation check failed ({type(error).__name__})", file=sys.stderr)
        sys.exit(1)
