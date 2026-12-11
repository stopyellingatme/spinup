"""The descriptor of one framework (issue #86, design section 3.1, JSON schema 1).

The runner looks for a descriptor in two places, in this order:
  1. runner/descriptors/<id>.json
  2. <apps-dir>/apps/<id>/fwbench.json (a checkout of spinup-framework-bench)

load() reads the file, fills the defaults of the optional keys, and validates it. A relative
`mapping` path resolves against the directory of the descriptor. A plain name resolves through
fw.dataset.mapping.load. env() gives the environment of one container start.
"""

import copy
import hashlib
import json
import math
import re
from pathlib import Path

from fw.dataset import mapping as mp
from fw.dataset.errors import Failure
from fw.harness.fwlib import HarnessError

HERE = Path(__file__).resolve().parent
DESCRIPTORS = HERE / "descriptors"

SCHEMA = 1
ID_RE = re.compile(r"^[a-z][a-z0-9_]{0,30}$")
TABLE_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")  # the same rule as pgops._NAME
FAMILIES = ("go", "ruby", "php", "python", "beam", "js", "rust")  # the families of ADR 0042 section 12.9
WORKLOADS = ("W1", "W2", "W3")
DATA_PATHS = ("idiomatic", "raw_sql")
BUILDS = ("spinup", "spinup-cacheoff")
MAX_CONNECTIONS = 40  # ADR 0042 section 10.5
MAX_SWEEP_POINTS = 6  # ADR 0042 section 16.1
CORES = ("1", "2")

REQUIRED = ("schema", "id", "name", "tier", "family", "workloads", "image", "mapping", "port", "env", "workers")

# The optional keys and their defaults. A descriptor of another framework may omit them.
DEFAULTS = {
    "data_path": "idiomatic",
    "data_path_note": None,
    "variant": None,
    "reference": False,
    "version": {"value": "unknown", "source": None},
    "seed_from": None,
    "session_lifetime_s": 86400,
    "cmd": [],
    "migrate": [],
    "knobs": {},
    "connections": None,
    "sweep": {"1": [], "2": []},
    "winner": None,
    "prewarm": [],
    "labels": [],
    "hash": {},
    "middleware": "",
    "config_sheet": "",
    "verified": False,
}


class DescriptorError(HarnessError):
    pass


def find(fid, apps_dir=None):
    """The path of the descriptor of `fid`. Raises DescriptorError when no file exists."""
    if not ID_RE.match(fid or ""):
        raise DescriptorError(f"the framework id {fid!r} is not valid",
                              "an id has lower-case letters, digits, and underscores, and starts with a letter",
                              "use an id such as spinup or rails")
    places = [DESCRIPTORS / f"{fid}.json"]
    if apps_dir:
        places.append(Path(apps_dir) / "apps" / fid / "fwbench.json")
    for path in places:
        if path.is_file():
            return path
    raise DescriptorError(f"no descriptor for the framework {fid}",
                          "these files do not exist: " + ", ".join(str(p) for p in places),
                          "pass --apps-dir with a checkout of spinup-framework-bench, or check the id")


def load(fid, apps_dir=None, harness_sha=""):
    """Loads, fills, validates, and expands the descriptor of `fid`.

    The result has the private keys _path, _dir, _sha256 (of the file bytes), and _mapping (the
    loaded mapping). Raises DescriptorError on any problem.
    """
    path = find(fid, apps_dir)
    raw = path.read_bytes()
    try:
        body = json.loads(raw)
    except ValueError as err:
        raise DescriptorError(f"the descriptor {path} is not JSON", str(err), "fix the JSON syntax of the file") from None
    if not isinstance(body, dict):
        raise DescriptorError(f"the descriptor {path} is not a JSON object", "the top level is not an object",
                              "write the descriptor as one JSON object")
    d = fill(body)
    errors = validate(d)
    if not errors and d["id"] != fid:
        errors.append(f"the id is {d['id']!r}, but the file belongs to {fid!r}")
    if errors:
        raise DescriptorError(f"the descriptor {path} is not valid", "; ".join(errors),
                              "fix the keys. See design section 3.1 and docs/contributing/perf-frameworks.md")
    d = expand_version(d, harness_sha)
    d["_path"], d["_dir"], d["_sha256"] = str(path), str(path.parent), hashlib.sha256(raw).hexdigest()
    d["_mapping"] = load_mapping(d)
    return d


def fill(body):
    """A copy of the descriptor with the defaults of the optional keys."""
    d = copy.deepcopy(body)
    for key, value in DEFAULTS.items():
        d.setdefault(key, copy.deepcopy(value))
    if isinstance(d.get("sweep"), dict):
        for c in CORES:
            d["sweep"].setdefault(c, [])
    return d


def _image_errors(image):
    if not isinstance(image, dict):
        return ["image is not an object"]
    if "build" in image:
        if image["build"] not in BUILDS:
            return [f"image.build is {image['build']!r}, and it must be one of {', '.join(BUILDS)}"]
        return []
    ref = image.get("ref")
    if not isinstance(ref, str) or not ref:
        return ["image needs build or ref"]
    errors = []
    name = ref.split("@", 1)[0]
    tag = name.rsplit(":", 1)[1] if ":" in name.rsplit("/", 1)[-1] else None
    if tag == "latest":
        errors.append(f"image.ref {ref!r} uses the tag latest. Use a fixed local tag or a digest")
    elif tag is None and "@" not in ref:
        errors.append(f"image.ref {ref!r} has no tag, so Docker reads it as latest. Use a fixed local tag or a digest")
    if not isinstance(image.get("binary"), str) or not image["binary"].startswith("/"):
        errors.append("image.binary must be the absolute path of the main binary in the image")
    return errors


def _knob_errors(where, knobs, env, workers, allow_workers):
    if not isinstance(knobs, dict):
        return [f"{where} is not an object"]
    errors = []
    for key in sorted(knobs):
        if not isinstance(knobs[key], str):  # F28: env() sends the value as it is
            errors.append(f"{where}.{key} is {knobs[key]!r}, and a knob value must be a text")
        if key in env:
            errors.append(f"{where} sets {key}, and env sets it too")
        if not allow_workers and any(key in (workers.get(c) or {}) for c in CORES):
            errors.append(f"{where} sets {key}, and workers sets it too")
    return errors


def validate(d):
    """Returns a list of errors. An empty list means the descriptor is valid."""
    errors = [f"the key {k!r} is missing" for k in REQUIRED if k not in d]
    if errors:
        return errors
    if d["schema"] != SCHEMA:
        errors.append(f"schema is {d['schema']!r}, and the runner reads schema {SCHEMA}")
    if not isinstance(d["id"], str) or not ID_RE.match(d["id"]):
        errors.append(f"id {d['id']!r} does not match {ID_RE.pattern}")
    if not isinstance(d["name"], str) or not d["name"]:
        errors.append("name must be a text")
    if not isinstance(d["tier"], int) or isinstance(d["tier"], bool):
        errors.append("tier must be an integer")
    if d["family"] not in FAMILIES:
        errors.append(f"family {d['family']!r} is not one of {', '.join(FAMILIES)}")
    if d["data_path"] not in DATA_PATHS:
        errors.append(f"data_path {d['data_path']!r} is not one of {', '.join(DATA_PATHS)}")
    wl = d["workloads"]
    if not isinstance(wl, list) or not wl or any(w not in WORKLOADS for w in wl) or wl != [w for w in WORKLOADS if w in wl]:
        errors.append(f"workloads {wl!r} must be a subset of {', '.join(WORKLOADS)}, in that order")
    if not isinstance(d["reference"], bool):
        errors.append("reference must be true or false")
    version = d["version"]
    if not isinstance(version, dict) or "value" not in version:
        errors.append("version must be an object with value and source")
    errors += _image_errors(d["image"])
    if not isinstance(d["mapping"], str) or not d["mapping"]:
        errors.append("mapping must be a name or a relative path")
    if d["seed_from"] is not None and (not isinstance(d["seed_from"], str) or not ID_RE.match(d["seed_from"])):
        errors.append(f"seed_from {d['seed_from']!r} is not a framework id")
    if not isinstance(d["session_lifetime_s"], int) or d["session_lifetime_s"] <= 0:
        errors.append("session_lifetime_s must be a positive integer")
    port = d["port"]
    if not isinstance(port, int) or isinstance(port, bool) or not 1 <= port <= 65535:
        errors.append(f"port {port!r} is not a TCP port")
    for key in ("cmd", "migrate", "prewarm", "labels"):
        if not isinstance(d[key], list) or not all(isinstance(x, str) for x in d[key]):
            errors.append(f"{key} must be a list of texts")
    if isinstance(d["prewarm"], list):  # F28: R1 puts each name in SQL, so each name is a plain identifier
        bad = [x for x in d["prewarm"] if isinstance(x, str) and not TABLE_RE.match(x)]
        if bad:
            errors.append(f"prewarm {bad!r} must be table names that match {TABLE_RE.pattern}")
    env = d["env"]
    if not isinstance(env, dict) or not all(isinstance(v, str) for v in env.values()):
        errors.append("env must be an object of texts")
        env = {}
    workers = d["workers"]
    if not isinstance(workers, dict) or any(c not in workers for c in CORES):
        errors.append("workers needs both keys \"1\" and \"2\" (ADR 0042 sections 4.5 and 19)")
        workers = {}
    else:
        for c in CORES:
            if not isinstance(workers[c], dict) or not all(isinstance(v, str) for v in workers[c].values()):
                errors.append(f"workers[{c!r}] must be an object of texts")
    errors += _knob_errors("knobs", d["knobs"], env, workers, allow_workers=False)
    conns = d["connections"]
    if conns is not None and (not isinstance(conns, int) or not 1 <= conns <= MAX_CONNECTIONS):
        errors.append(f"connections {conns!r} must be from 1 to {MAX_CONNECTIONS}")
    sweep = d["sweep"]
    if not isinstance(sweep, dict):
        errors.append("sweep must be an object with the keys \"1\" and \"2\"")
    else:
        for c in CORES:
            points = sweep.get(c, [])
            if not isinstance(points, list):
                errors.append(f"sweep[{c!r}] must be a list")
                continue
            if len(points) > MAX_SWEEP_POINTS:
                errors.append(f"sweep[{c!r}] has {len(points)} points, and the limit is {MAX_SWEEP_POINTS}")
            ids = set()
            for i, point in enumerate(points):
                where = f"sweep[{c!r}][{i}]"
                if not isinstance(point, dict) or not {"id", "connections", "knobs"} <= set(point):
                    errors.append(f"{where} needs id, connections, and knobs")
                    continue
                if not isinstance(point["id"], str) or not ID_RE.match(point["id"]):  # F28
                    errors.append(f"{where}.id {point['id']!r} does not match {ID_RE.pattern}")
                elif point["id"] in ids:
                    errors.append(f"{where} repeats the id {point['id']!r}")
                else:
                    ids.add(point["id"])
                pc = point["connections"]
                if not isinstance(pc, int) or not 1 <= pc <= MAX_CONNECTIONS:
                    errors.append(f"{where}.connections {pc!r} must be from 1 to {MAX_CONNECTIONS}")
                # A sweep point may change a worker key (main loop ruling), but not a key of env.
                errors += _knob_errors(f"{where}.knobs", point["knobs"], env, workers, allow_workers=True)
    winner = d["winner"]
    if winner is not None and (not isinstance(winner, dict) or any(
            c in winner and not (isinstance(winner[c], dict) and "point" in winner[c]) for c in CORES)):
        errors.append("winner must be null or {\"1\": {\"point\", \"score\"}, \"2\": ...}")
    if isinstance(winner, dict):
        for c, entry in winner.items():
            if c not in CORES:
                errors.append(f"winner[{c!r}] must use a core count of 1 or 2")
                continue
            if not isinstance(entry, dict) or "point" not in entry:
                continue
            points = sweep.get(c, []) if isinstance(sweep, dict) else []
            if not isinstance(points, list) or not any(isinstance(p, dict) and p.get("id") == entry["point"] for p in points):
                errors.append(f"winner[{c!r}].point {entry['point']!r} must name a point in sweep[{c!r}]")
            for key in ("score", "saturation"):
                if key in entry:
                    value = entry[key]
                    if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value) or value <= 0:
                        errors.append(f"winner[{c!r}].{key} {value!r} must be a positive number")
    if not isinstance(d["verified"], bool):
        errors.append("verified must be true or false")
    return errors


def check_set(descs, reference_expect=None):
    """Checks the descriptors of one session together. Returns a list of errors."""
    errors = []
    refs = [d["id"] for d in descs if d["reference"]]
    if len(refs) > 1:
        errors.append("two or more descriptors are the reference: " + ", ".join(refs))
    if not refs and not reference_expect:
        errors.append("no listed descriptor is the reference, and --reference-expect is absent (ADR 0042 section 9.2.7)")
    ids = {d["id"] for d in descs}
    for d in descs:
        if d["seed_from"] and d["seed_from"] not in ids:
            errors.append(f"{d['id']} seeds from {d['seed_from']}, and that framework is not in the session")
    return errors


def expand_version(d, harness_sha):
    d = dict(d)
    d["version"] = {k: (v.replace("{harness_sha}", harness_sha) if isinstance(v, str) else v)
                    for k, v in d["version"].items()}
    return d


def expand(value, database_url, port):
    return value.replace("{database_url}", database_url).replace("{port}", str(port))


def env(d, cores, database_url, point=None, extra=None):
    """The environment of one container start, as a dict.

    The merge order is env, then workers[cores], then the knobs (of `point`, or the default knobs),
    then `extra`. The placeholders {database_url} and {port} are expanded.
    """
    out = {k: expand(v, database_url, d["port"]) for k, v in d["env"].items()}
    out.update(d["workers"][str(cores)])
    knobs = d["knobs"] if point is None else point["knobs"]
    out.update({k: expand(str(v), database_url, d["port"]) for k, v in knobs.items()})
    out.update(extra or {})
    return out


def winner_point(d, cores):
    """The sweep point selected for this core count, or None when no winner exists."""
    entry = (d.get("winner") or {}).get(str(cores))
    if entry is None:
        return None
    return next((p for p in d["sweep"][str(cores)] if p["id"] == entry["point"]), None)


def load_mapping(d):
    """Loads the mapping of a descriptor. A relative path resolves against the descriptor directory."""
    name = d["mapping"]
    target = name
    if "/" in name or name.endswith(".json"):
        target = str((Path(d["_dir"]) / name).resolve())
    try:
        return mp.load(target)
    except Failure as err:
        raise DescriptorError(f"the mapping of {d['id']} does not load", err.message, err.hint) from None


def public(d):
    """The descriptor without the private keys (for the result file)."""
    return {k: v for k, v in d.items() if not k.startswith("_")}
