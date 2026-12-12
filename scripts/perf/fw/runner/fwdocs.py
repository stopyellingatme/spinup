"""Generate the benchmark reference page and static SVG charts."""
import math
import re
from html import escape
from pathlib import Path
import lib
import perf
from . import fwreport, result

STEM = "framework-benchmark"
COLUMNS = (0, 1, 2, 3, 4, 7, 14)
STYLE = """
.surface { fill: #ffffff; }
.core1 { fill: #257de0; }
.core2 { fill: #f47230; }
.ink { fill: #191919; }
.secondary { fill: #666666; }
.grid { stroke: #e7e7e7; stroke-width: 0.5; }
.baseline { stroke: #c2c2c2; stroke-width: 1; }
text { font-family: Arial, sans-serif; font-size: 12px; }
.heading { font-size: 18px; font-weight: bold; }
.status { font-size: 10px; }
@media (prefers-color-scheme: dark) {
.surface { fill: #191919; }
.core1 { fill: #338ced; }
.core2 { fill: #e76624; }
.ink { fill: #efefef; }
.secondary { fill: #9c9c9c; }
.grid { stroke: #303030; }
.baseline { stroke: #474747; }
}
"""


def _headline(data):
    """Select the published columns from the report's canonical W2 renderer.

    Keep escaped cells intact, including literal pipes in framework labels.
    """
    lines = []
    fwreport._headline(lines, data, "W2")
    return [re.split(r"(?<!\\)\|", line)[1:-1] for line in lines
            if line.startswith("| ")][1:]


def _publication(data):
    meta = data.get("meta", {})
    status = meta.get("status", "unknown")
    unverified = any(not fw.get("descriptor", {}).get("body", {}).get("verified", False)
                     for _, fw in fwreport._frameworks(data))

    def marked(value):
        if isinstance(value, dict):
            return any(marked(value[k]) for k in sorted(value))
        if isinstance(value, list):
            return any(marked(v) for v in value)
        return isinstance(value, str) and "not for publication" in value.lower()

    unpublished = marked(data)
    preliminary = status != "complete" or unverified or unpublished
    done, total = result.progress(data)
    reason = f"The run status is {fwreport.md_cell(status)} ({done} of {total} units)."
    if unverified:
        reason += " Some rows are not verified."
    if unpublished:
        reason += " Labels mark this result as not for publication."
    return preliminary, reason


def _median(value):
    return value.get("median") if isinstance(value, dict) else value


def _series(data, latency):
    rows = []
    for fw_id, fw in fwreport._frameworks(data):
        desc = fw.get("descriptor", {}).get("body", {})
        values = []
        for core in ("1", "2"):
            summary = fwreport._summary(fw, core, "W2")
            if fw.get("status") != "ok":
                value, text = None, "failed: " + fw.get("status", "unknown")
            elif "W2" not in desc.get("workloads", ["W1", "W2"]):
                value, text = None, "not run (workload)"
            elif not fw.get("cores", {}).get(core):
                value, text = None, "not run (core count)"
            elif latency:
                text = fwreport._rate_cell(fw, core, "W2", "A")
                value = _median(summary.get("open", {}).get("A", {}).get("p99"))
                if text in ("pending (pilot #99)", "n/a (below rate A)", "no data"):
                    value = None
            else:
                value = _median(summary.get("saturation"))
                text = fwreport._range(summary.get("saturation"))
            values.append((value, text))
        rows.append((desc.get("name", fw_id), values))
    return rows


def _chart(data, latency, sha, preliminary, rates):
    rows = _series(data, latency)
    title = "W2 p99 latency at rate A, ms" if latency else "W2 requests per second (higher is better)"
    subtitle = f"Lower is better. Rate A: {rates[0]} req/s on 1 core, {rates[1]} req/s on 2 cores."
    top, left, span = 112, 190, 410
    bottom = top + len(rows) * 46
    height = bottom + 76
    numbers = [v for _, values in rows for v, _ in values if v is not None]
    target = max(numbers, default=1) / 3
    magnitude = 10 ** math.floor(math.log10(target)) if target > 0 else 1
    step = next(n * magnitude for n in (1, 2, 5, 10) if n * magnitude >= target)
    maximum = step * 3
    out = [f'<svg xmlns="http://www.w3.org/2000/svg" width="720" height="{height}" viewBox="0 0 720 {height}" role="img" aria-labelledby="title description">',
           f'<title id="title">{escape(title)}</title>',
           '<desc id="description">Grouped bars compare 1 core and 2 cores. Missing measurements show their status. '
           + escape(f'Commit {sha}. ' + (subtitle if latency else 'Higher is better.')) + '</desc>',
           '<style>' + STYLE + '</style>', f'<rect class="surface" width="720" height="{height}"/>']

    def text(x, y, value, cls="ink", extra=""):
        out.append(f'<text x="{x}" y="{y}" class="{cls}" {extra}>{escape(str(value))}</text>')

    text(20, 30, title, "ink heading")
    if latency:
        text(20, 53, subtitle, "secondary")
    for i, core in enumerate((1, 2)):
        x = left + i * 115
        out.append(f'<rect x="{x}" y="77" width="14" height="12" class="core{core}"/>')
        text(x + 21, 88, f'{core} core' + ('s' if core == 2 else ''))
    for tick in range(4):
        x = left + tick * span / 3
        out.append(f'<line x1="{x:.2f}" x2="{x:.2f}" y1="{top}" y2="{bottom}" class="{"baseline" if tick == 0 else "grid"}"/>')
        tick_label = f'{tick * step:,.1f}' if step < 1 else f'{tick * step:,.0f}'
        text(f'{x:.2f}', bottom + 23, tick_label, "secondary", 'text-anchor="middle"')
    for row, (name, values) in enumerate(rows):
        y = top + row * 46 + 4
        text(left - 12, y + 19, name, extra='text-anchor="end"')
        for i, (value, status) in enumerate(values):
            bar_y = y + i * 14
            if value is None:
                if i == 0 or status != values[0][1] or values[0][0] is not None:  # a failed row states its status once
                    text(left + 6, bar_y + 10, status, "secondary status")
                continue
            label = f'{value:,.1f}' if latency and value < 100 else f'{value:,.0f}'
            width = max(0, value / maximum * span)
            end = left + width
            radius = min(4, width)
            path = (f'M {left} {bar_y} H {end-radius:.2f} Q {end:.2f} {bar_y} {end:.2f} {bar_y+4} '
                    f'V {bar_y+8} Q {end:.2f} {bar_y+12} {end-radius:.2f} {bar_y+12} H {left} Z')
            out.extend(['<g class="bar">',
                        '<title>' + escape(f'{name}, {i+1} core' + ('s' if i else '') + f': {label} ' + ('ms' if latency else 'req/s')) + '</title>',
                        f'<path class="core{i+1}" d="{path}"/>'])
            text(f'{end+6:.2f}', bar_y + 10, label)
            out.append('</g>')
    text(20, height - 16, f'Commit {sha}.' + (' Preliminary.' if preliminary else ''), "secondary")
    out.append('</svg>')
    return '\n'.join(out) + '\n'


def build(data):
    """Return three deterministic UTF-8 document sources, keyed by filename."""
    meta = data.get("meta", {})
    machine = meta.get("machine", {})
    full_sha = meta.get("repo", {}).get("sha", "no data")
    sha = fwreport.md_cell(full_sha[:12])
    preliminary, reason = _publication(data)
    rates = [fwreport._number(meta.get("rates", {}).get("A", {}).get(core)) for core in ("1", "2")]
    out = ['---', 'title: Framework benchmark', 'parent: Reference', 'nav_order: 10', '---', '', '# Framework benchmark', '']
    if preliminary:
        out.extend(['**Preliminary.** ' + reason, ''])
    # Fixture notes remain explicit in the generated placeholder.
    out.extend(fwreport.md_cell(note) + '\n' for note in meta.get("label_notes", []) if 'placeholder' in note.lower())
    out.extend(['W2 measures an authenticated list request on 1 core and on 2 cores.',
                # docs/adr is not on the published site (docs/_config.yml exclude), so link to GitHub at the result commit
                f'See [ADR 0042](https://github.com/stopyellingatme/spinup/blob/{full_sha}/docs/adr/0042-framework-comparison.md#21-reporting)'
                ' for the test design.',
                f'The machine uses {fwreport.md_cell(machine.get("cpu", "no data"))} and {fwreport.md_cell(machine.get("os", "no data"))}.',
                'This result measures cost on this setup. It does not rank frameworks in general.', '',
                f'Numbers from commit {sha} ({fwreport.md_cell(meta.get("started", "no data")[:10])}).', '',
                '| Framework | Data path | W2 req/s 1 core | W2 req/s 2 cores | Scaling | p99 ms at rate A (1 core / 2 cores) | Label |',
                '|---|---|---|---|---|---|---|'])
    out.extend('|' + '|'.join(row[i] for i in COLUMNS) + '|' for row in _headline(data))
    out.extend(['', f'![W2 requests per second on 1 and 2 cores, commit {sha}]({STEM}-w2.svg)', '',
                f'W2 requests per second from commit {sha}.', '',
                f'![p99 latency at rate A, commit {sha}]({STEM}-latency.svg)', '',
                f'Commit {sha}. Rate A: {rates[0]} req/s on 1 core, {rates[1]} req/s on 2 cores.', '', '## Limits', ''])
    out.extend(f'{i}. {limit}' for i, limit in enumerate(fwreport.LIMITS, 1))
    slug = perf.cpu_slug(machine.get('cpu', 'unknown'))
    link = f'https://github.com/stopyellingatme/spinup/blob/{full_sha}/perf/baseline/frameworks/{slug}.md'
    out.extend(['', '## Full report', '', f'Read the [full report]({link}) for commit {sha}.', ''])
    return {f'{STEM}.md': '\n'.join(out),
            f'{STEM}-w2.svg': _chart(data, False, full_sha[:12], preliminary, rates),
            f'{STEM}-latency.svg': _chart(data, True, full_sha[:12], preliminary, rates)}


def write(data, out_dir):
    directory = Path(out_dir)
    sources = build(data)
    try:
        directory.mkdir(parents=True, exist_ok=True)
        for name, source in sorted(sources.items()):
            (directory / name).write_text(source, encoding='utf-8')
    except OSError as exc:
        raise lib.Failure(f'docs write failed because {exc}', 'check the output directory permissions') from exc
    return [directory / name for name in sorted(sources)]
