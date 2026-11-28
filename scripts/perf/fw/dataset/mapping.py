"""The mapping file of a framework: the names and requests that the dataset tools need."""

import json
import re
from pathlib import Path

from fw.dataset.errors import Failure

HERE = Path(__file__).resolve().parent
_IDENT = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
COLUMN_KEYS = ("user", "title", "body", "created", "updated")
REQUIRED = ("framework", "schema", "protocol", "table", "columns", "cookie_name", "healthz_path", "list_path",
            "email_pattern", "password", "signup", "signin")


def load(name_or_path):
    """Loads a mapping by framework name (mappings/<name>.json) or by file path, and validates it."""
    p = Path(name_or_path)
    if not p.suffix:
        p = HERE / "mappings" / f"{name_or_path}.json"
    try:
        m = json.loads(p.read_text(encoding="utf-8"))
    except OSError as e:
        raise Failure(f"cannot read the mapping {p}: {e.strerror}", "give a mapping name or a path of a JSON file") from None
    except ValueError as e:
        raise Failure(f"the mapping {p} is not JSON: {e}", "fix the JSON syntax of the file") from None
    validate(m, str(p))
    return m


def validate(m, where="the mapping"):
    missing = [k for k in REQUIRED if k not in m]
    if missing:
        raise Failure(f"{where} misses the keys {', '.join(missing)}", "add the keys. See README.md in scripts/perf/fw/dataset")
    if m["schema"] not in ("neutral", "framework"):
        raise Failure(f'{where}: "schema" is {m["schema"]!r}', 'use "neutral" or "framework"')
    if m["protocol"] not in ("prepared", "simple"):
        raise Failure(f'{where}: "protocol" is {m["protocol"]!r}', 'use "prepared" or "simple"')
    if not _IDENT.match(m["table"]):
        raise Failure(f"{where}: the table name {m['table']!r} is not a plain identifier", "use letters, digits, and underscores")
    for k in COLUMN_KEYS:
        c = m["columns"].get(k)
        if not c or not _IDENT.match(c):
            raise Failure(f"{where}: the column {k!r} is {c!r}", "name the column with a plain identifier")
    for k in ("signup", "signin"):
        for f in ("method", "path", "body", "ok_status"):
            if f not in m[k]:
                raise Failure(f"{where}: {k} misses {f!r}", "add the key")
    if "user_id_path" not in m["signin"]:
        raise Failure(f"{where}: signin misses user_id_path", 'name the JSON path of the user id, for example "user.id"')


def email(m, n):
    return m["email_pattern"].format(n=n)


def render_body(template, values):
    """Fills {name} in the string values of a JSON template."""
    if isinstance(template, str):
        return template.format(**values)
    if isinstance(template, dict):
        return {k: render_body(v, values) for k, v in template.items()}
    if isinstance(template, list):
        return [render_body(v, values) for v in template]
    return template


def json_path(doc, path):
    """Reads a dotted path such as user.id. Returns None when a step is absent."""
    cur = doc
    for part in path.split("."):
        if not isinstance(cur, dict) or part not in cur:
            return None
        cur = cur[part]
    return cur
