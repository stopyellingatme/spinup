"""The checker of the neutral W2 contract. It has no library: contract.json is for readers.

The rules (issue #85):
- The body is a JSON object with the key "items". Other top-level keys are allowed.
- "items" has exactly 50 objects with exactly the five fields id, title, body, created_at, updated_at.
- The timestamps are RFC 3339 strings. They are compared as instants, so any offset form is fine.
- The ids rise. The items are the notes of the cookie owner, the first 50 by id.
"""

import json
import re
from datetime import datetime, timedelta, timezone

if __package__ in (None, ""):  # run as a script
    raise SystemExit("contract.py is a library. Run: python3 -m fw.dataset.conformance")

from fw.dataset.errors import Failure

FIELDS = ("id", "title", "body", "created_at", "updated_at")
ITEM_COUNT = 50

_RFC3339 = re.compile(
    r"^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?([Zz]|[+-]\d{2}:\d{2})$")


def parse_instant(text):
    """Returns the instant of an RFC 3339 string as an aware datetime in UTC, or raises ValueError."""
    if not isinstance(text, str):
        raise ValueError("not a string")
    m = _RFC3339.match(text)
    if not m:
        raise ValueError("not an RFC 3339 timestamp")
    y, mo, d, h, mi, s, frac, zone = m.groups()
    micro = int((frac or "0")[:6].ljust(6, "0"))
    if int(s) == 60:  # a leap second is the first instant of the next minute
        s = "59"
        extra = timedelta(seconds=1)
    else:
        extra = timedelta(0)
    dt = datetime(int(y), int(mo), int(d), int(h), int(mi), int(s), micro, tzinfo=timezone.utc) + extra
    if zone not in ("Z", "z"):
        sign = 1 if zone[0] == "+" else -1
        dt -= sign * timedelta(hours=int(zone[1:3]), minutes=int(zone[4:6]))
    return dt


def _fail(who, what, hint):
    return Failure(f"W2 for {who}: {what}", hint)


def check_w2(body, who="the cookie", expected=None):
    """Checks one W2 body (bytes). `expected` is the list of the 50 rows of the owner, or None.

    A row of `expected` is a dict with the five fields. Timestamps there are RFC 3339 strings.
    Raises Failure at the first problem.
    """
    try:
        doc = json.loads(body)
    except ValueError as e:
        raise _fail(who, f"the body is not JSON ({e})", "read the body of the answer and the app log") from None
    if not isinstance(doc, dict) or "items" not in doc:
        raise _fail(who, 'the body is not an object with the key "items"',
                    'return {"items": [...]} for the list route')
    items = doc["items"]
    if not isinstance(items, list):
        raise _fail(who, '"items" is not an array', 'return {"items": [...]} for the list route')
    if len(items) != ITEM_COUNT:
        raise _fail(who, f"the list has {len(items)} items, the contract needs {ITEM_COUNT}",
                    "apply LIMIT 50 and check that the seed has 100 notes for the user")
    last_id = None
    for pos, it in enumerate(items):
        where = f"item {pos}"
        if not isinstance(it, dict):
            raise _fail(who, f"{where} is not an object", "return one object for each note")
        keys = set(it)
        missing = [k for k in FIELDS if k not in keys]
        extra = sorted(keys - set(FIELDS))
        if missing:
            raise _fail(who, f"{where} misses the field {', '.join(missing)}",
                        "return exactly id, title, body, created_at, and updated_at")
        if extra:
            raise _fail(who, f"{where} has the extra field {', '.join(extra)}",
                        "remove the field from the note object. The contract has five fields")
        if isinstance(it["id"], bool) or not isinstance(it["id"], int):
            raise _fail(who, f"{where} has an id that is not an integer", "return the id as a JSON integer")
        for k in ("title", "body"):
            if not isinstance(it[k], str):
                raise _fail(who, f"{where} has a {k} that is not a string", f"return {k} as a JSON string")
        for k in ("created_at", "updated_at"):
            try:
                parse_instant(it[k])
            except ValueError:
                raise _fail(who, f"{where} has a {k} that is not an RFC 3339 timestamp: {it[k]!r}",
                            "write the timestamps like 2026-01-01T00:00:00Z") from None
        if last_id is not None and it["id"] <= last_id:
            raise _fail(who, f"{where} has the id {it['id']} after the id {last_id}", "order the list by id")
        last_id = it["id"]
    if expected is not None:
        if len(expected) != ITEM_COUNT:
            raise Failure(f"the database has {len(expected)} notes for {who}, the contract needs {ITEM_COUNT}",
                          "run the seed again")
        for pos, (it, exp) in enumerate(zip(items, expected)):
            for k in ("id", "title", "body"):
                if it[k] != exp[k]:
                    raise _fail(who, f"item {pos} has {k} {_short(it[k])}, the database has {_short(exp[k])}. "
                                "These are not the notes of this user, or the data is stale",
                                "check the owner filter of the list query and remove each response cache")
            for k in ("created_at", "updated_at"):
                if parse_instant(it[k]) != parse_instant(exp[k]):
                    raise _fail(who, f"item {pos} has {k} {it[k]!r}, the database has {exp[k]!r}",
                                "return the stored instant without a change")
    return doc


def _short(v):
    s = repr(v)
    return s if len(s) <= 40 else s[:37] + "..."
