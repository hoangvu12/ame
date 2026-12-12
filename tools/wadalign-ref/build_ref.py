"""Builds Rose's WadAlign patch for skin packages and prints what it writes, as JSON.

Usage: python -I build_ref.py <rose dir> <DATA/FINAL dir> <map id or 0> < packages.txt

The packages are read from stdin, one path per line.

Each package is built alone, then all together; for each build it prints the
packages placed and every slot written (WAD, offset, size, SHA-256 of the
bytes). Packages with GameData edits are left out, as internal/wadalign
leaves them out. Its live test compares its own builds with this.
"""
import hashlib
import json
import logging
import sys
import zipfile
from pathlib import Path

sys.path.insert(0, sys.argv[1])
logging.disable(logging.WARNING)

from injection.wadalign.build import PatchBuilder  # noqa: E402
from injection.wadalign.gamedata import read_declarations  # noqa: E402


def build(final_dir, map_id, packages):
    builder = PatchBuilder(Path(final_dir), map_id)
    for p in packages:
        try:
            has_gamedata = bool(read_declarations(Path(p)))
        except (ValueError, KeyError, zipfile.BadZipFile):
            has_gamedata = False
        if not has_gamedata:
            builder.add(Path(p))
    out = {"skins": builder.skins, "wads": [], "error": ""}
    if builder.skins:
        try:
            patch = builder.patch()
        except Exception as e:
            out["error"] = f"{type(e).__name__}: {e}"
            return out
        for w in patch.wads:
            out["wads"].append({
                "game": w.game,
                "toc_sha256": w.toc_sha256,
                "slots": [{"off": s.off, "csz": s.csz, "sha256": hashlib.sha256(s.data).hexdigest()} for s in w.slots],
            })
    return out


final_dir, map_id = sys.argv[2], int(sys.argv[3]) or None
packages = [line.strip() for line in sys.stdin if line.strip()]
builds = [build(final_dir, map_id, [p]) for p in packages]
if len(packages) > 1:
    builds.append(build(final_dir, map_id, packages))
json.dump(builds, sys.stdout)
