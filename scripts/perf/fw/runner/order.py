"""The stable session order uses SHA-256 Fisher-Yates shuffles."""
import hashlib
import json
import re


def seed_hex(sha: str):
    seed = sha[:8].lower()
    if not re.fullmatch(r"[0-9a-f]{8}", seed):
        raise ValueError("order seed failed because the commit has no eight-digit hex prefix\nTry: use the harness commit")
    return seed


def shuffle(items: list, seed: str, phase: str, round_index: int) -> list:
    out = sorted(items)
    for i in range(len(out) - 1, 0, -1):
        digest = hashlib.sha256(f"fwbench-order:{seed}:{phase}:{round_index}:{i}".encode()).digest()
        j = int.from_bytes(digest[:8], "big") % (i + 1)
        out[i], out[j] = out[j], out[i]
    return out


def build_plan(ids: list[str], cores: list[int], p, seed: str):
    seed = seed_hex(seed)
    pairs = [[fw_id, core] for fw_id in sorted(set(ids)) for core in sorted(set(cores))]
    return {"seed": seed, "phases": [
        {"name": name, "rounds": [shuffle(pairs, seed, name, i) for i in range(count)]}
        for name, count in (("rate", p.rate_repeats), ("measured", p.repeats), ("sustainable", 1), ("starts", 1))]}


def plan_digest(plan: dict):
    return hashlib.sha256(json.dumps(plan, sort_keys=True).encode()).hexdigest()
