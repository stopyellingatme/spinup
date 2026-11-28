#!/usr/bin/env python3
"""Helpers of cores.sh that change files.

usage: envfiles.py hide|restore <app dir>   renames the environment files of a generated app, so a
                                            generator finds no database URL and skips its migrate step
       envfiles.py drop <work dir> <path>... deletes generated paths inside the work directory
"""
import shutil
import sys
from pathlib import Path

cmd, args = sys.argv[1], sys.argv[2:]
if cmd in ("hide", "restore"):
    app = Path(args[0])
    for e in (app / ".env", app / "api" / ".env"):
        h = e.with_name(e.name + ".perf")
        if cmd == "hide" and e.exists():
            e.rename(h)
        if cmd == "restore" and h.exists():
            h.rename(e)
elif cmd == "drop":
    work = Path(args[0]).resolve()
    for a in args[1:]:
        p = Path(a)
        if work not in p.resolve().parents:
            sys.exit(f"refused: {p} is not inside {work}")
        if p.is_dir():
            shutil.rmtree(p)
        elif p.exists():
            p.unlink()
else:
    sys.exit(__doc__)
