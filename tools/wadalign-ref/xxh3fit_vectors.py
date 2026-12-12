"""Prints the Go tables of internal/wadalign/xxh3fit's reference vectors.

Run with the venv that has Rose's dependencies (numpy, xxhash 4.0.1), passing
the path of Rose's checkout: python -I xxh3fit_vectors.py <rose>
"""
import hashlib
import sys

sys.path.insert(0, sys.argv[1])

from injection.wadalign.xxh3_align import (  # noqa: E402
    _tail_plan,
    choose_construction,
    solve_xxh3_64_at_block,
    solve_xxh3_64_suffix,
)


def stream(key: str, n: int) -> bytes:
    out = bytearray()
    i = 0
    while len(out) < n:
        out += hashlib.sha256(f"{key}|{i}".encode()).digest()
        i += 1
    return bytes(out[:n])


def target(key: str) -> int:
    return int.from_bytes(hashlib.sha256(f"t|{key}".encode()).digest()[:8], "little")


def sha(b: bytes) -> str:
    return hashlib.sha256(b).hexdigest()


def tail_fits(total: int, prefix: int) -> bool:
    return _tail_plan(total, (total - 1) // 1024 * 1024, prefix) is not None


CHOOSE_TOTALS = (241, 255, 256, 300, 1000, 1023, 1024, 1025, 1088, 1089, 1104, 1105, 1150, 1216, 1217,
                 1280, 1281, 2047, 2048, 2049, 2100, 2200, 3000, 5000, 65_537, 1_000_003)
SWEEP_LAST = 3200
SOLVE_TOTALS = (241, 256, 300, 1000, 1024, 1025, 1089, 1100, 1150, 1216, 1217, 1279, 1280, 1300,
                2047, 2048, 2049, 2100, 2200, 3000, 5000, 65_536, 65_537, 65_600, 1_000_003,
                2_097_152, 3_000_017)
BLOCK_TOTALS = (1025, 2048, 2049, 5000, 65_600, 1_000_003)


def choose_seq(total: int) -> str:
    return ",".join(choose_construction(p, total) or "" for p in range(total + 1))


def tail_seq(total: int) -> str:
    return "".join("1" if tail_fits(total, p) else "0" for p in range(total + 1))


def solve_prefixes(total: int) -> list[int]:
    last_start = (total - 1) // 1024 * 1024
    base = max(0, last_start - 1024)
    cands = {0, 1, total // 2, base + 100, base + 900, last_start - 1, last_start, last_start + 1,
             total - 300, total - 100, total - 80, total - 40, total - 32, total - 31, total}
    return sorted(p for p in cands if 0 <= p <= total)


print("var chooseVectors = []struct {\n\ttotal            int\n\tchoose, tailFits string\n}{")
for total in CHOOSE_TOTALS:
    print(f'\t{{{total}, "{sha(choose_seq(total).encode())}", "{sha(tail_seq(total).encode())}"}},')
print("}\n")

sweep = hashlib.sha256()
for total in range(1, SWEEP_LAST + 1):
    sweep.update(f"{choose_seq(total)};{tail_seq(total)}\n".encode())
print(f'const chooseSweepLast, chooseSweep = {SWEEP_LAST}, "{sweep.hexdigest()}"\n')

seen = set()
print("var solveVectors = []struct {\n\ttotal, prefix int\n\tzeroFiller    bool\n\tconstruction  string\n\tsha256        string\n}{")
for total in SOLVE_TOTALS:
    for p in solve_prefixes(total):
        for zero in (False, True):
            key = f"{total}|{p}|{int(zero)}"
            prefix = stream("p|" + key, p)
            filler = bytes(total - p) if zero else stream("f|" + key, total - p)
            mode = choose_construction(p, total) or ""
            try:
                out = sha(solve_xxh3_64_suffix(prefix, total, target(key), filler=filler))
            except ValueError:
                out = ""
            assert (out == "") == (mode == "")
            seen.add(mode)
            print(f'\t{{{total}, {p}, {"true" if zero else "false"}, "{mode}", "{out}"}},')
print("}\n")
assert seen == {"tail", "block", "last32", ""}, seen

print("var atBlockVectors = []struct {\n\ttotal, block int\n\tsha256       string\n}{")
for total in BLOCK_TOTALS:
    nb = (total - 1) // 1024
    for block in sorted({-1, 0, 1, nb // 2, nb - 1, nb}):
        key = f"{total}|{block}"
        try:
            out = sha(solve_xxh3_64_at_block(stream("b|" + str(total), total), target(key), block))
        except ValueError:
            out = ""
        print(f'\t{{{total}, {block}, "{out}"}},')
print("}")
