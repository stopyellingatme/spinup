"""The web suite: the embed binary that serves the SvelteKit SPA (ADR 0034 sections 1 and 6, ADR 0041).

The scenario app: `spinup new` with the modules ci and auth, then
`g resource note title:string body:text?` with its web pages. bun is the only JavaScript tool:
the suite installs the web packages from the bun cache (`bun install --frozen-lockfile
--offline`), runs `spinup build` (the SPA build with `bun --bun run build`, then
`go build -tags embedweb`), migrates a new database, and starts the binary.

Phases:
  1. Conformance (no timing): GET / answers index.html as br with `Vary: Accept-Encoding` and
     `Cache-Control: no-cache`, a script-src with a hash for each inline script and no
     'unsafe-inline', an ETag with a 304 on revalidation, and the SPA fallback on the sign-in
     page. An immutable asset answers br with the immutable Cache-Control and no ETag. A
     failure stops the suite and records nothing.
  2. Records: the bundle bytes (scripts/perf/bundle.py), the first-load bytes of the sign-in
     page, the binary size, the load on the index page, and the build time of
     `bun --bun run build`.
"""

import base64
import hashlib
import http.client
import json
import os
import re
import subprocess
import time
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import bundle  # noqa: E402
import lib  # noqa: E402
import suite_app  # noqa: E402

SUITE = "web"
MODULES = "ci,auth"
RESOURCE = ["note", "title:string", "body:text?"]
LOGIN_PATH = "/login"
CONCURRENCY = 32
STACK_VERSIONS = Path("internal") / "stackversions" / "stackversions.yaml"
IMMUTABLE_CACHE = "public, max-age=31536000, immutable"
INLINE_SCRIPT = re.compile(r"<script(?![^>]*\bsrc\s*=)[^>]*>(.*?)</script>", re.S | re.I)
VERSION = re.compile(r"(\d+)\.(\d+)\.(\d+)")


# ---------------------------------------------------------------------------
# bun
# ---------------------------------------------------------------------------


def bun_floor(repo):
    """The npm.bun pin of stackversions.yaml: the lowest bun that builds the SPA."""
    path = Path(repo) / STACK_VERSIONS
    section = None
    try:
        lines = path.read_text().splitlines()
    except OSError as e:
        raise lib.Failure(f"cannot read {path}: {e.strerror}", f"restore {STACK_VERSIONS} from git") from e
    for line in lines:
        if line and not line[0].isspace() and not line.startswith("#"):
            section = line.split()[0]
        elif section == "npm:":
            parts = line.split()
            if len(parts) >= 2 and parts[0] == "bun:":
                return parts[1]
    raise lib.Failure(f"{path} has no npm.bun pin, so the suite does not know the lowest bun",
                      f"restore {STACK_VERSIONS} from git")


def version_tuple(text):
    m = VERSION.search(text or "")
    return tuple(int(x) for x in m.groups()) if m else None


def find_bun(ctx, env=None):
    """The first bun at or above the floor and its version: SPINUP_BUN, then PATH, then ~/.spinup-ci/bin.

    A bun below the floor is skipped: an old bun can exit 0 and write no build/index.html.
    """
    env = env or ctx.cmd_env()
    floor = bun_floor(ctx.repo)
    want = version_tuple(floor)
    candidates = []
    pinned = env.get("SPINUP_BUN", "")
    if pinned:
        candidates.append(Path(pinned) / "bun" if Path(pinned).is_dir() else Path(pinned))
    candidates += [Path(d) / "bun" for d in env.get("PATH", "").split(os.pathsep) if d]
    candidates.append(Path.home() / ".spinup-ci" / "bin" / "bun")
    rejected = []
    for c in candidates:
        if not (c.is_file() and os.access(c, os.X_OK)):
            continue
        try:
            out = subprocess.run([str(c), "--version"], capture_output=True, text=True, timeout=60).stdout.strip()
        except (OSError, subprocess.SubprocessError):
            out = ""
        have = version_tuple(out)
        if have and want and have >= want:
            return c.resolve(), out
        rejected.append(f"{c} ({out or 'unknown version'})")
    if rejected:
        raise lib.Failure(f"every bun on PATH is below the floor {floor}: " + ", ".join(rejected),
                          "run scripts/ci/install-tools.sh bun, or set SPINUP_BUN to a bun "
                          f"{floor} or newer")
    raise lib.Failure("bun is not on PATH, and the web suite needs bun to install and build the web app",
                      "run scripts/ci/install-tools.sh bun, or run the suite with make perf (it puts "
                      "~/.spinup-ci/bin first on PATH)")


def web_env(ctx, bun, **extra):
    """The run env with the directory of the chosen bun first on PATH."""
    env = ctx.cmd_env(**extra)
    env["PATH"] = str(Path(bun).parent) + os.pathsep + env.get("PATH", "")
    return env


# ---------------------------------------------------------------------------
# Small helpers
# ---------------------------------------------------------------------------


def http_get(port, path, headers=None):
    """One GET request. Returns (status, headers with lower-case names, body bytes)."""
    c = http.client.HTTPConnection("127.0.0.1", port, timeout=30)
    try:
        c.request("GET", path, headers=headers or {})
        r = c.getresponse()
        return r.status, {k.lower(): v for k, v in r.getheaders()}, r.read()
    finally:
        c.close()


def loadgen(ctx, url, concurrency=CONCURRENCY, headers=(), warmup="1s"):
    """Runs scripts/perf/loadgen against url. Returns its JSON. Failure on any failed request."""
    argv = [ctx.loadgen, "-url", url, "-c", str(concurrency), "-d", ctx.n("5s", "2s")]
    if warmup:
        argv += ["-warmup", warmup]
    for h in headers:
        argv += ["-header", h]
    rc, so, se = lib.run(argv, timeout=300, capture=True, check=False)
    try:
        res = json.loads(so)
    except ValueError:
        raise lib.Failure(f"loadgen printed no JSON (exit code {rc}):\n" + "\n".join((so + se).splitlines()[-8:]),
                          "run scripts/perf/loadgen by hand against the URL")
    if rc != 0 or res.get("errors"):
        raise lib.Failure(f"loadgen saw {res.get('errors')} failed requests of {res.get('requests')} at {url} "
                          f"(first: {res.get('first_error')})", "read the server logs and check the route")
    return res


# ---------------------------------------------------------------------------
# Setup
# ---------------------------------------------------------------------------


def generate(ctx, bun, parent, name="app"):
    """`spinup new` and the note resource with its web pages. Returns the app dir."""
    env = web_env(ctx, bun)
    argv = [ctx.cli, "new", name, "--module", lib.APP_MODULE, "--modules", MODULES, "--no-git", "--non-interactive"]
    lib.run(argv, cwd=parent, env=env, timeout=900, capture=True)
    app = Path(parent) / name
    # Hide .env and DATABASE_URL, so the generator runs no migrate post-step.
    hidden = lib._hide_env(app)
    try:
        lib.run([ctx.cli, "g", "resource", *RESOURCE, "--non-interactive"], cwd=app, env=env, timeout=900,
                capture=True)
    finally:
        lib._restore_env(hidden)
    return app


def bun_install(ctx, bun, web):
    """Installs the web packages from the bun cache. Failure with a Try: line when it cannot."""
    rc, so, se = lib.run([bun, "install", "--frozen-lockfile", "--offline"], cwd=web, env=web_env(ctx, bun),
                         timeout=900, capture=True, check=False)
    if rc != 0:
        tail = "\n".join((so + se).splitlines()[-10:])
        raise lib.Failure(f"bun install --frozen-lockfile --offline failed in {web} with exit code {rc}: the bun "
                          f"cache does not have every package of bun.lock\n{tail}",
                          f"fill the cache once with the network (cd {web} && bun install --frozen-lockfile), "
                          f"then run the suite again")


def spinup_build(ctx, bun, app):
    """`spinup build`: the SPA build, then the API binary with the embedded web files. Returns the binary."""
    lib.run([ctx.cli, "build"], cwd=app, env=web_env(ctx, bun), timeout=3600, capture=True)
    binary = app / "api" / "bin" / "api"
    if not binary.is_file():
        raise lib.Failure(f"spinup build wrote no {binary}", f"run spinup build by hand in {app}")
    if not (app / "web" / "build" / "index.html").is_file():
        raise lib.Failure(f"spinup build wrote no {app / 'web' / 'build' / 'index.html'}",
                          f"run bun --bun run build in {app / 'web'} and read its output")
    return binary


def migrated_db(ctx, binary, prefix):
    """A new database with the migrations of binary. Returns its URL."""
    _, url = lib.create_db(ctx, prefix)
    env = ctx.cmd_env(DATABASE_URL=url, SPINUP_ENV="production", LOG_LEVEL="warn")
    env.pop("SPINUP_KIT_REPLACE", None)
    lib.run([binary, "migrate", "up"], cwd=ctx.tmp("mig"), env=env, timeout=300, capture=True)
    return url


# ---------------------------------------------------------------------------
# Conformance
# ---------------------------------------------------------------------------


def fail(what, hint="read the server logs in the scratch directory"):
    raise lib.Failure(f"web conformance: {what}", hint)


def script_hash(body):
    """The CSP source of one inline script body: 'sha256-<base64>'."""
    return "'sha256-" + base64.b64encode(hashlib.sha256(body.encode()).digest()).decode() + "'"


def check_script_src(csp, page, path):
    """script-src exists, has no 'unsafe-inline', and has the hash of each inline script of page."""
    script_src = next((d.strip() for d in csp.split(";") if d.strip().startswith("script-src")), "")
    if not script_src or "unsafe-inline" in script_src:
        fail(f"the script-src of GET {path} is {script_src!r}; it must exist and not allow 'unsafe-inline'",
             "check app.WithSPA in kit/app (ADR 0034 section 1.8)")
    sources = script_src.split()[1:]
    for body in INLINE_SCRIPT.findall(page):
        if body.strip() and script_hash(body) not in sources:
            fail(f"the script-src of GET {path} has no {script_hash(body)} for an inline script of index.html",
                 "check the script hashes of app.WithSPA in kit/app (ADR 0034 section 1.8)")


def check_revalidation(port, path, headers=None):
    """The answer has an ETag, and If-None-Match with it answers 304 with no body."""
    st, hdr, _ = http_get(port, path, headers)
    etag = hdr.get("etag")
    if st != 200 or not etag:
        fail(f"GET {path} answered {st} with ETag {etag!r}; a 200 with an ETag is required")
    st2, _, body = http_get(port, path, {**(headers or {}), "If-None-Match": etag})
    if st2 != 304:
        fail(f"GET {path} with If-None-Match {etag} answered {st2}, not 304")
    if body:
        fail(f"the 304 answer of {path} has a body of {len(body)} bytes")
    return etag


def check_encoded(port, path, cache):
    """GET path with Accept-Encoding: br answers 200 as br, with Vary and the Cache-Control cache."""
    st, hdr, _ = http_get(port, path, {"Accept-Encoding": "br, gzip"})
    if st != 200:
        fail(f"GET {path} answered {st}, not 200")
    if hdr.get("content-encoding") != "br":
        fail(f"GET {path} with Accept-Encoding: br answered content-encoding {hdr.get('content-encoding')!r}, "
             f"not br", "check precompress in web/svelte.config.js and the index of app.WithSPA")
    if "accept-encoding" not in hdr.get("vary", "").lower():
        fail(f"GET {path} answered Vary {hdr.get('vary')!r}, which does not name Accept-Encoding")
    if hdr.get("cache-control") != cache:
        fail(f"GET {path} answered Cache-Control {hdr.get('cache-control')!r}, not {cache!r}",
             "check the cache headers of app.WithSPA in kit/app (ADR 0034 section 1.7)")
    return hdr


def conformance(port):
    """The checks of ADR 0034 section 1 against the embed binary. Returns the HTML of the sign-in page."""
    hdr = check_encoded(port, "/", "no-cache")
    _, _, plain = http_get(port, "/")
    page = plain.decode("utf-8", "replace")
    check_script_src(hdr.get("content-security-policy", ""), page, "/")
    check_revalidation(port, "/", {"Accept-Encoding": "br, gzip"})
    assets = [p for p in bundle.page_targets(page, "/") if p.startswith("/_app/immutable/")]
    if not assets:
        fail("index.html loads no script from /_app/immutable/")
    asset_hdr = check_encoded(port, assets[0], IMMUTABLE_CACHE)
    if asset_hdr.get("etag"):
        fail(f"GET {assets[0]} answered ETag {asset_hdr['etag']!r}; a file under _app/immutable gets no ETag",
             "check the ETag rule of app.WithSPA in kit/app (ADR 0034 section 1.6)")
    st, _, login = http_get(port, LOGIN_PATH)
    if st != 200 or login != plain:
        fail(f"the anonymous GET {LOGIN_PATH} answered {st} with {len(login)} bytes; the SPA fallback must answer "
             f"200 with index.html ({len(plain)} bytes)")
    return login.decode("utf-8", "replace")


# ---------------------------------------------------------------------------
# Records
# ---------------------------------------------------------------------------


def bundle_records(build, recs, login_html):
    b = bundle.measure(build)
    largest = ", ".join(f"{f['file']} {f['raw_bytes']}" for f in b["largest"])
    note = (f"scripts/perf/bundle.py measure: {b['files']} .js and .css files under _app/immutable of the SPA "
            f"build (web/build of bun --bun run build); the .br and .gz siblings are summed apart. "
            f"Largest: {largest}")
    for metric, field in (("web_bundle_raw_bytes", "raw_bytes"), ("web_bundle_br_bytes", "br_bytes"),
                          ("web_bundle_gz_bytes", "gz_bytes")):
        recs.append(lib.record(SUITE, metric, "B", [b[field]], note=note, metric_class="deterministic"))
    try:
        first, count = bundle.first_load_br_bytes(login_html, LOGIN_PATH, build)
    except bundle.BundleError as e:
        raise lib.Failure(str(e), e.hint) from e
    recs.append(lib.record(SUITE, "web_first_load_br_bytes_login", "B", [first], metric_class="deterministic",
                           note=f"the brotli bytes of the {count} modulepreload and script targets of index.html, "
                                f"which the embed binary answers for the anonymous GET {LOGIN_PATH} (the plain "
                                f"size when a file has no .br sibling); CSS and lazy route chunks not counted"))
    return b


def run(ctx):
    recs = ctx.live
    meta = ctx.suite_meta.setdefault(SUITE, {})
    bun, version = find_bun(ctx)
    meta["bun"] = version
    parent = ctx.tmp("web")
    servers = []
    try:
        app = generate(ctx, bun, parent)
        web = app / "web"
        build = web / "build"
        bun_install(ctx, bun, web)
        binary = spinup_build(ctx, bun, app)
        url = migrated_db(ctx, binary, "web")
        srv = suite_app.Server(ctx, binary, url, ctx.tmp("web-cwd"))
        servers.append(srv)
        srv.wait_ready()
        login_html = conformance(srv.port)
        lib.log("web conformance (embed binary): passed")

        meta["bundle"] = bundle_records(build, recs, login_html)
        recs.append(lib.record(SUITE, "embed_binary_size", "B", [binary.stat().st_size],
                               metric_class="deterministic",
                               note=f"api/bin/api of spinup build (modules {MODULES} and the note resource; go build "
                                    f"-tags embedweb -trimpath, not stripped) with the precompressed web files "
                                    f"inside"))
        lib.write_results(ctx)

        base = f"http://127.0.0.1:{srv.port}"
        recs.append(lib.measure(
            ctx, SUITE, "embed_index_rps", lambda i, warm: loadgen(ctx, base + "/",
                                                                   headers=["Accept-Encoding: br, gzip"])["rps"],
            n=ctx.n(3, 1), unit="req/s", better="higher",
            note=f"GET / with Accept-Encoding: br, gzip against the embed binary (SPINUP_ENV=production, "
                 f"LOG_LEVEL=info): index.html.br from the embedded file index. loadgen -c {CONCURRENCY} "
                 f"-d {ctx.n('5s', '2s')} -warmup 1s; one server for all samples"))
        srv.stop()
        servers.remove(srv)
        lib.write_results(ctx)

        def build_fn(i, warm):
            t = time.perf_counter()
            lib.run([bun, "--bun", "run", "build"], cwd=web, env=web_env(ctx, bun), timeout=1800, capture=True)
            return time.perf_counter() - t

        recs.append(lib.measure(
            ctx, SUITE, "web_build_time", build_fn, n=ctx.n(3, 1), unit="s", warmup=0,
            note=f"bun --bun run build (bun {version}: vite build with adapter-static and precompress) of the "
                 f"generated app after the setup build of spinup build, with the packages installed"))
        # The build is deterministic, so the bytes must match the first measure.
        if bundle.measure(build)["raw_bytes"] != meta["bundle"]["raw_bytes"]:
            ctx.notes.append("web suite: a second build changed the client bundle bytes; the bundle records come "
                             "from the first build")
        lib.write_results(ctx)
    finally:
        for s in servers:
            s.stop()
        suite_app.rmtree(parent)
    return recs
