"""Prints the Go table of internal/wadalign/zstd's reference vectors.

Run with python-zstandard 0.25.0 (zstd 1.5.7), the version Rose pins.
"""
import hashlib

import zstandard


def sample(n: int) -> bytes:
    out = bytearray()
    i = 0
    while len(out) < n:
        out += hashlib.sha256(f"s|{i}".encode()).hexdigest().encode() * (1 + i % 3)
        out += bytes(i % 97)
        i += 1
    return bytes(out[:n])


def frame(data: bytes, level: int, hint):
    if hint is None:
        return zstandard.ZstdCompressor(level=level, write_content_size=True, write_checksum=False).compress(data)
    params = zstandard.ZstdCompressionParameters.from_level(
        level, source_size=hint, write_content_size=1, write_checksum=0)
    return zstandard.ZstdCompressor(compression_params=params).compress(data)


assert zstandard.ZSTD_VERSION == (1, 5, 7)
for n in (0, 1, 1000, 70_000, 300_000):
    for level in range(1, 23):
        for hint in (None, 131072, 4_000_000):
            out = frame(sample(n), level, hint)
            print(f'\t{{{n}, {level}, {hint or 0}, "{hashlib.sha256(out).hexdigest()}"}},')
