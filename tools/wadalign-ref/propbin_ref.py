"""Writes Rose's propbin and bintree results on real BINs for internal/wadalign/propbin's live test.

Usage: python -I propbin_ref.py ROSE_DIR OUT_DIR GAME_FINAL_DIR SKINS_DIR

Extracts BINs from the game's WADs (GAME_FINAL_DIR is Game/DATA/FINAL) and from
cached ame skin packages (SKINS_DIR holds <championId>/<skinId>/*.fantome) into
OUT_DIR/bins, runs Rose's code on them and writes OUT_DIR/cases.json: per case an
operation, its inputs, and what Rose returned (SHA-256 of the bytes) or
the name of the exception it raised.
"""
import bisect
import gzip
import hashlib
import json
import os
import re
import struct
import sys
import zipfile

ROSE, OUT, GAME, SKINS = sys.argv[1:5]
sys.path.insert(0, ROSE)

from injection.wadalign import bintree as T  # noqa: E402
from injection.wadalign import propbin as P  # noqa: E402
from injection.wadalign.wad import decompress, path_hash, wad_toc_data, wad_toc_file  # noqa: E402

os.makedirs(os.path.join(OUT, "bins"), exist_ok=True)
cases = []


def sha(b: bytes) -> str:
    return hashlib.sha256(b).hexdigest()


def unpack(raw: bytes, kind: int) -> bytes:
    if kind == 0:
        return raw
    if kind == 1:
        return gzip.decompress(raw)
    if kind in (3, 4):
        return decompress(raw)
    return b""


def wad_bins(path: str):
    _head, toc = wad_toc_file(path)
    with open(path, "rb") as f:
        for ph, e in sorted(toc.items(), key=lambda kv: kv[1]["idx"]):
            if e["usz"] < 12:
                continue
            f.seek(e["off"])
            try:
                data = unpack(f.read(e["csz"]), e["type"])
            except Exception:
                continue
            if data[:4] == b"PROP":
                yield ph, data


def wad_entry(path: str, game_path: str):
    _head, toc = wad_toc_file(path)
    e = toc.get(path_hash(game_path))
    if e is None:
        return None
    with open(path, "rb") as f:
        f.seek(e["off"])
        return unpack(f.read(e["csz"]), e["type"])


saved = {}


def save(name: str, data: bytes) -> str:
    if name not in saved:
        with open(os.path.join(OUT, "bins", name), "wb") as f:
            f.write(data)
        saved[name] = data
    return name


def run(op: str, args: dict, fn):
    try:
        expect = fn()
    except Exception as ex:
        expect = {"error": type(ex).__name__}
    cases.append({"op": op, "args": args, "expect": expect})


def object_starts(data: bytes, pb) -> list:
    pos = 12 + sum(2 + len(d) for d in pb.dependencies) + 4 + 4 * pb.object_count
    starts = []
    for blob in pb.objects:
        starts.append(pos + 4)
        pos += 4 + len(blob)
    return starts


PATH_RE = re.compile(rb"[A-Za-z0-9_/. \-]{1,200}\.(?:tex|dds|skn|skl|anm|scb|sco|bin|troybin|bnk|wpk)")


def generic(name: str):
    data = saved[name]
    run("roundtrip", {"bin": name}, lambda: {"sha": sha(P.PropBin.parse(data).to_bytes())})
    pb = P.PropBin.parse(data)

    def tree():
        h, failed, decoded = hashlib.sha256(), [], {}
        for i, blob in enumerate(pb.objects):
            try:
                obj = T.decode_object(pb.classes[i], blob)
                out = T.encode_object(obj)
            except Exception:
                failed.append(i)
                h.update(b"N")
                continue
            decoded[i] = obj
            h.update(b"Y" + struct.pack("<I", len(out)) + out)
        return {"sha": h.hexdigest(), "failed": failed}, decoded

    result, decoded = tree()
    cases.append({"op": "tree", "args": {"bin": name}, "expect": result})

    starts = object_starts(data, pb)
    texts, string_at = {}, []
    for m in PATH_RE.finditer(data):
        for s in range(m.start(), m.end()):
            if s >= 2 and struct.unpack_from("<H", data, s - 2)[0] == m.end() - s:
                text = data[s:m.end()]
                if text.lower() not in texts and len(texts) < 25:
                    texts[text.lower()] = b"ASSETS/Moved/%d/" % len(texts) + text.rsplit(b"/", 1)[-1]
                if text.lower() in texts:
                    string_at.append(s - 2)
                break
    files = {}

    def collect(v):
        if v.kind == T.FILE and len(files) < 25:
            n = struct.unpack("<Q", v.data)[0]
            files.setdefault(n, (n * 0x9E3779B97F4A7C15 + 1) & 0xFFFFFFFFFFFFFFFF)
        elif v.kind in T.CONTAINERS or v.kind == T.OPTION:
            for item in v.data[1]:
                collect(item)
        elif v.kind == T.MAP:
            for k, item in v.data[2]:
                collect(k)
                collect(item)
        elif v.kind in T.STRUCTS and v.data is not None:
            for f in v.data.fields:
                collect(f.value)

    for obj in decoded.values():
        for f in obj.fields:
            collect(f.value)
    targets = {i: [] for i in range(pb.object_count)}
    for at in string_at:
        i = bisect.bisect_right(starts, at) - 1
        if i >= 0:
            targets[i].append(at - starts[i])
    for i, blob in enumerate(pb.objects):
        for n in files:
            needle, at = struct.pack("<Q", n), blob.find(struct.pack("<Q", n))
            while at >= 0:
                targets[i].append(at)
                at = blob.find(needle, at + 1)
    targets = {i: sorted(set(t)) for i, t in targets.items()}

    def rewrite(with_targets: bool):
        h, none, changed = hashlib.sha256(), 0, 0
        for i, blob in enumerate(pb.objects):
            out = T.rewrite_paths(blob, texts, files, targets[i] if with_targets else None)
            if out is None:
                none += 1
                h.update(b"N")
            else:
                changed += out != blob
                h.update(b"Y" + struct.pack("<I", len(out)) + out)
        return {"sha": h.hexdigest(), "none": none, "changed": changed}

    args = {
        "bin": name,
        "texts": {k.decode("latin1"): v.decode("latin1") for k, v in texts.items()},
        "files": {str(k): str(v) for k, v in files.items()},
    }
    run("rewrite", args, lambda: rewrite(False))
    run("rewrite", dict(args, targets=[targets[i] for i in range(pb.object_count)]), lambda: rewrite(True))

    def dummy(length, index):
        p = P.PropBin.parse(data)
        p.append_dummy(length, path_index=index)
        return {"sha": sha(p.to_bytes())}

    run("dummy", {"bin": name, "len": 1234, "index": 100}, lambda: dummy(1234, 100))


for champion_id in sorted(os.listdir(SKINS), key=lambda s: (len(s), s))[:8]:
    cdir = os.path.join(SKINS, champion_id)
    if not os.path.isdir(cdir):
        continue
    for skin_id in sorted(os.listdir(cdir))[:1]:
        pkgs = sorted(p for p in os.listdir(os.path.join(cdir, skin_id)) if p.endswith(".fantome"))
        if not pkgs:
            continue
        z = zipfile.ZipFile(os.path.join(cdir, skin_id, pkgs[0]))
        wads = [n for n in z.namelist() if n.lower().endswith(".wad.client")]
        if not wads:
            continue
        champ = wads[0].rsplit("/", 1)[-1].split(".")[0]
        wad = z.read(wads[0])
        for ph, e in sorted(wad_toc_data(wad).items(), key=lambda kv: kv[1]["idx"]):
            data = unpack(wad[e["off"]:e["off"] + e["csz"]], e["type"])
            if data[:4] == b"PROP":
                generic(save(f"pkg-{skin_id}-{ph:016x}.bin", data))
        game_wad = os.path.join(GAME, "Champions", f"{champ}.wad.client")
        skin = int(skin_id) % 1000
        target = wad_entry(game_wad, f"data/characters/{champ}/skins/skin{skin}.bin") if os.path.exists(game_wad) else None
        if target is not None:
            generic(save(f"game-{champ}-skin{skin}.bin", target))

game_wads = ["Global.wad.client", "UI.wad.client", "Companions.wad.client"]
game_wads += [os.path.join("Maps", "Shipping", m) for m in sorted(os.listdir(os.path.join(GAME, "Maps", "Shipping")))
              if re.fullmatch(r"Map\d+\.wad\.client", m)]
for game_wad in game_wads:
    stem = os.path.basename(game_wad).split(".")[0]
    for n, (ph, data) in enumerate(wad_bins(os.path.join(GAME, game_wad))):
        if n % 40 == 0:
            generic(save(f"{stem}-{ph:016x}.bin", data))

for n in (0, 1, 65500):
    run("cost", {"len": n}, lambda: {"value": P.dummy_entry_cost(n)})

with open(os.path.join(OUT, "cases.json"), "w") as f:
    json.dump(cases, f)
ops = {}
for c in cases:
    key = c["op"] + (" (error)" if "error" in c["expect"] else "")
    ops[key] = ops.get(key, 0) + 1
print(json.dumps({"bins": len(saved), "cases": len(cases), "ops": ops}))
