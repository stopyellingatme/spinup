"""Summaries and latency histograms with the load generator layout."""
import math
import statistics


def summary(values: list[float]) -> dict | None:
    if not values:
        return None
    mean = statistics.mean(values)
    cv = statistics.stdev(values) / mean if len(values) > 1 and mean else None
    return {"n": len(values), "median": statistics.median(values), "min": min(values),
            "max": max(values), "cv": cv, "cv_flag": cv is not None and cv > .05}


def hist_index(ns: int) -> int:
    ns = min(max(0, ns), (1 << 40) - 1)
    b = (ns | 2047).bit_length() - 11
    return b * 1024 + (ns >> b)


def hist_bounds(i: int) -> tuple[int, int]:
    b = 0 if i < 2048 else i // 1024 - 1
    low = (i - b * 1024) << b
    return low, low + (1 << b) - 1


def merge(hists: list[dict]) -> dict:
    out = {"unit": "ns", "sig_digits": hists[0]["sig_digits"] if hists else 3, "total": 0, "sum_ns": 0, "max_ns": 0, "counts": []}
    counts = {}
    for h in hists:
        if h["unit"] != "ns" or h["sig_digits"] != out["sig_digits"]:
            raise ValueError("histogram merge failed because the layouts differ\nTry: use ns histograms with three significant digits")
        for i, count in h["counts"]:
            counts[i] = counts.get(i, 0) + count
        for key in ("total", "sum_ns"):
            out[key] += h[key]
        out["max_ns"] = max(out["max_ns"], h["max_ns"])
    out["counts"] = [[i, count] for i, count in sorted(counts.items())]
    return out


def quantile_ns(h: dict, p: float) -> int:
    if not h["total"]:
        return 0
    rank = max(math.ceil(p * h["total"] - 1e-9), 1)
    seen = 0
    for i, count in sorted(h["counts"]):
        seen += count
        if seen >= rank:
            return min(hist_bounds(i)[1], h["max_ns"])
    return h["max_ns"]


def percentiles_ms(h: dict) -> dict:
    out = {key: round(quantile_ns(h, p) / 1e6, 3)
           for key, p in (("p50", .5), ("p90", .9), ("p99", .99), ("p999", .999))}
    if h["total"] < 10000:
        out["p999"] = None
    out.update(max=round(h["max_ns"] / 1e6, 3),
               mean=round(h["sum_ns"] / h["total"] / 1e6, 3) if h["total"] else 0,
               samples=h["total"])
    return out


def placement_spread(by_placement: dict[str, list[float]]) -> dict:
    groups = [by_placement.get(key, []) for key in ("A", "B")]
    if not all(groups):
        return {"spread": None, "repeat_spread": None, "flag": None}
    spread = abs(statistics.median(groups[0]) - statistics.median(groups[1]))
    repeat_spread = max(max(x) - min(x) for x in groups)
    return {"spread": spread, "repeat_spread": repeat_spread, "flag": spread > repeat_spread}
