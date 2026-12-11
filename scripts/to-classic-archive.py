#!/usr/bin/env python3
"""Convert an OCI/hybrid image tarball into a classic (pre-containerd) `docker save` archive.

Docker Desktop with the containerd image store writes `docker save` output as a
hybrid OCI layout (blobs/sha256/..., gzip-compressed layers). RouterOS
`/container add file=...` was built around the classic layout:

    manifest.json
    repositories
    <config-sha>.json
    <layer-id>/layer.tar   (uncompressed)

Usage: to-classic-archive.py IN.tar OUT.tar [REPO:TAG]
Standard library only.
"""
import gzip
import hashlib
import io
import json
import sys
import tarfile


def read_member(tf, name):
    f = tf.extractfile(name)
    if f is None:
        raise SystemExit(f"missing member {name}")
    return f.read()


def add_bytes(out, name, data):
    info = tarfile.TarInfo(name)
    info.size = len(data)
    info.mode = 0o644
    out.addfile(info, io.BytesIO(data))


def add_dir(out, name):
    info = tarfile.TarInfo(name)
    info.type = tarfile.DIRTYPE
    info.mode = 0o755
    out.addfile(info)


def main():
    if len(sys.argv) not in (3, 4):
        raise SystemExit(__doc__)
    src, dst = sys.argv[1], sys.argv[2]
    with tarfile.open(src) as tf:
        manifest = json.loads(read_member(tf, "manifest.json"))
        if len(manifest) != 1:
            raise SystemExit(f"expected exactly one image in {src}, got {len(manifest)}")
        m = manifest[0]
        repotag = sys.argv[3] if len(sys.argv) == 4 else (m.get("RepoTags") or ["image:latest"])[0]
        config = read_member(tf, m["Config"])
        diff_ids = json.loads(config)["rootfs"]["diff_ids"]
        if len(diff_ids) != len(m["Layers"]):
            raise SystemExit("layer count does not match config diff_ids")

        config_name = hashlib.sha256(config).hexdigest() + ".json"
        layer_paths = []
        with tarfile.open(dst, "w", format=tarfile.USTAR_FORMAT) as out:
            add_bytes(out, config_name, config)
            for layer_name, diff_id in zip(m["Layers"], diff_ids):
                blob = read_member(tf, layer_name)
                raw = gzip.decompress(blob) if blob[:2] == b"\x1f\x8b" else blob
                digest = "sha256:" + hashlib.sha256(raw).hexdigest()
                if digest != diff_id:
                    raise SystemExit(f"layer digest mismatch: {digest} != {diff_id}")
                layer_dir = diff_id.split(":", 1)[1]
                add_dir(out, layer_dir + "/")
                add_bytes(out, f"{layer_dir}/VERSION", b"1.0")
                add_bytes(out, f"{layer_dir}/layer.tar", raw)
                layer_paths.append(f"{layer_dir}/layer.tar")

            new_manifest = [{"Config": config_name, "RepoTags": [repotag], "Layers": layer_paths}]
            add_bytes(out, "manifest.json", json.dumps(new_manifest).encode())
            repo, _, tag = repotag.rpartition(":")
            top = layer_paths[-1].split("/", 1)[0]
            add_bytes(out, "repositories", json.dumps({repo: {tag: top}}).encode())
    print(f"wrote {dst} ({repotag}, {len(layer_paths)} layers)")


if __name__ == "__main__":
    main()
