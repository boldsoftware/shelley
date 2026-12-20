#!/usr/bin/env python3
"""Pack each subdirectory under templates/ into a deterministic .tar.gz.

Deterministic headers (sorted paths, zero mtime/uid/gid, normalized mode,
empty gzip filename/mtime) keep the embedded archives byte-identical across
fresh checkouts (on a given zlib implementation) so Go's build cache hits
for shelley/templates and its importers.
"""

import gzip
import io
import os
import stat
import sys
import tarfile
import tempfile


def pack_dir(src_dir: str) -> bytes:
    buf = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", fileobj=buf, mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.GNU_FORMAT) as tf:
            for root, dirnames, filenames in os.walk(src_dir):
                dirnames[:] = sorted(d for d in dirnames if d != ".DS_Store")
                filenames = sorted(f for f in filenames if f != ".DS_Store")

                rel_root = os.path.relpath(root, src_dir)
                if rel_root != ".":
                    info = tarfile.TarInfo(name=rel_root.replace(os.sep, "/"))
                    info.type = tarfile.DIRTYPE
                    info.mode = 0o755
                    info.mtime = 0
                    info.uid = 0
                    info.gid = 0
                    info.uname = ""
                    info.gname = ""
                    tf.addfile(info)

                for name in filenames:
                    full = os.path.join(root, name)
                    rel = os.path.relpath(full, src_dir).replace(os.sep, "/")
                    st = os.lstat(full)
                    info = tarfile.TarInfo(name=rel)
                    info.mtime = 0
                    info.uid = 0
                    info.gid = 0
                    info.uname = ""
                    info.gname = ""
                    if stat.S_ISLNK(st.st_mode):
                        info.type = tarfile.SYMTYPE
                        info.linkname = os.readlink(full)
                        info.mode = 0o777
                        tf.addfile(info)
                    elif stat.S_ISREG(st.st_mode):
                        info.type = tarfile.REGTYPE
                        info.mode = 0o755 if (st.st_mode & 0o111) else 0o644
                        info.size = st.st_size
                        with open(full, "rb") as f:
                            tf.addfile(info, f)
    return buf.getvalue()


def main() -> None:
    templates_dir = sys.argv[1] if len(sys.argv) > 1 else "templates"
    for entry in sorted(os.listdir(templates_dir)):
        src_dir = os.path.join(templates_dir, entry)
        if not os.path.isdir(src_dir):
            continue
        out_path = os.path.join(templates_dir, f"{entry}.tar.gz")
        data = pack_dir(src_dir)
        try:
            with open(out_path, "rb") as existing:
                if existing.read() == data:
                    continue
        except OSError:
            pass
        fd, tmp_path = tempfile.mkstemp(dir=templates_dir, prefix=f".{entry}.tar.gz.")
        try:
            with os.fdopen(fd, "wb") as f:
                f.write(data)
            os.chmod(tmp_path, 0o644)
            os.replace(tmp_path, out_path)
        except BaseException:
            os.unlink(tmp_path)
            raise


if __name__ == "__main__":
    main()
