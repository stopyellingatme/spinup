"""The spinup images of the framework benchmark (design section 3.3).

The build makes the CLI, generates the scenario app (the app suite of perf.py), builds the static
linux binary of the engine architecture (amd64 or arm64), and puts it in a scratch image fwbench-spinup:<key>. The cache-off variant
(ADR 0042 section 17 rows 2) builds the same app with a go build overlay that sets
sessionCacheMaxBytes to 0. Two go test runs prove that the overlay reaches the kit. No kit file
changes.
"""

import hashlib
import json
import os
import re
import shutil
from pathlib import Path
from types import SimpleNamespace

import lib
from fw.harness import fwlib
from fw.harness.fwlib import HarnessError

IMAGE = "fwbench-spinup"
IMAGE_CACHEOFF = "fwbench-spinup-cacheoff"
CODEC = Path("kit/auth/session_codec.go")
CODEC_LINE = re.compile(r"^\tsessionCacheMaxBytes   = 1024$", re.M)
CODEC_PATCHED = "\tsessionCacheMaxBytes   = 0"
TEST_NAME = "zz_fwbench_cacheoff_test.go"
DOCKERFILE = 'FROM scratch\nCOPY api /api\nENTRYPOINT ["/api"]\n'
BUILD_ENV = {"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "arm64"}  # the default GOARCH; a Builder uses its platform


def build_env_for(platform):
    """BUILD_ENV with the GOARCH of the engine platform."""
    return {**BUILD_ENV, "GOARCH": platform.goarch}

CACHEOFF_TEST = '''package auth

// This file exists only in a go build overlay of the framework benchmark (design section 3.3).
// It proves that the overlay of session_codec.go reaches the kit of the generated app.

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestFwbenchCacheOff(t *testing.T) {
	want, err := strconv.Atoi(os.Getenv("FWBENCH_WANT_ENTRIES"))
	if err != nil {
		t.Fatalf("FWBENCH_WANT_ENTRIES is not a number: %v", err)
	}
	c := &sessionCodec{}
	values := map[string]any{"user_id": int64(7), "role": "member"}
	deadline := time.Unix(1900000000, 0)
	raw, err := c.Encode(deadline, values)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, _, err := c.Decode(raw); err != nil {
			t.Fatalf("decode %d: %v", i, err)
		}
	}
	c.mu.Lock()
	got := len(c.entries)
	c.mu.Unlock()
	if got != want {
		t.Fatalf("the decode cache has %d entries, want %d", got, want)
	}
}
'''


class ImageError(HarnessError):
    """A build step failed. `check` names the step for the record."""

    def __init__(self, check, what, why, hint):
        super().__init__(what, why, hint)
        self.check = check


def git(repo, *args):
    _, out, _ = lib.run(["git", "-C", str(repo), *args], capture=True, timeout=120)
    return out


def cache_key(repo, git_out=None, goarch=None):
    """HEAD[:12], plus -dirty-<sha256 of 'git diff HEAD'>[:8] for a dirty tree, plus -<goarch> when given."""
    git_out = git_out or (lambda *a: git(repo, *a))
    key = git_out("rev-parse", "HEAD").strip()[:12]
    diff = git_out("diff", "HEAD")
    if diff:
        key += "-dirty-" + hashlib.sha256(diff.encode()).hexdigest()[:8]
    if goarch:
        key += "-" + goarch
    return key


def build_env(repo, jobs=2):
    """The env of the Go builds: lib.Ctx._base_env with the kit replace, then GOFLAGS=-p=<jobs>."""
    env = lib.Ctx._base_env(SimpleNamespace(kit=Path(repo) / "kit"))
    env["GOFLAGS"] = f"-p={int(jobs)}"
    return env


def patch_codec(text):
    """The patched text of session_codec.go. The line must match exactly one time."""
    found = CODEC_LINE.findall(text)
    if len(found) != 1:
        raise ImageError("patch", "the cache-off patch does not apply",
                         f"{CODEC} has {len(found)} lines that match {CODEC_LINE.pattern!r}, and the patch needs exactly 1",
                         "update CODEC_LINE in spinupimg.py to the current line of the kit")
    return CODEC_LINE.sub(CODEC_PATCHED, text)


def overlays(repo, cdir):
    """Writes the patched codec, the test, and the two overlay files. Returns (control, patched) paths."""
    cdir = Path(cdir)
    cdir.mkdir(parents=True, exist_ok=True)
    codec = Path(repo) / CODEC
    patched = cdir / "session_codec.go"
    patched.write_text(patch_codec(codec.read_text()))
    test = cdir / TEST_NAME
    test.write_text(CACHEOFF_TEST)
    test_target = str(codec.parent / TEST_NAME)
    control = cdir / "overlay-control.json"
    control.write_text(json.dumps({"Replace": {test_target: str(test)}}, indent=1, sort_keys=True))
    full = cdir / "overlay.json"
    full.write_text(json.dumps({"Replace": {test_target: str(test), str(codec): str(patched)}}, indent=1, sort_keys=True))
    build = cdir / "overlay-build.json"
    build.write_text(json.dumps({"Replace": {str(codec): str(patched)}}, indent=1, sort_keys=True))
    return control, full, build


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


class Builder:
    """Builds the spinup images. `run` is lib.run or a fake with the same signature."""

    def __init__(self, repo, work, docker, jobs=2, run=None, out=print, gen_app=None, resources=None,
                 platform=None, commit=None):
        self.repo = Path(repo)
        self.work = Path(work)
        self.docker = docker
        self.jobs = jobs
        self.run = run or lib.run
        self.out = out
        self.gen_app = gen_app or lib.gen_app
        self.resources = resources
        self.platform = platform  # None: read the engine platform at the first build
        self.commit = commit  # a resume with another runner commit uses the images of this commit, and builds none
        self.key = None

    def engine(self):
        """The platform of the engine (one docker info call). Every build step uses it."""
        if self.platform is None:
            self.platform = fwlib.engine_platform(self.docker)
        return self.platform

    @property
    def dir(self):
        return self.work / "spinup" / self.key

    def tag(self, variant=None):
        return f"{IMAGE_CACHEOFF if variant == 'cacheoff' else IMAGE}:{self.key}"

    def _image_id(self, tag):
        out = self.docker("image", "inspect", tag, "--format", "{{.Id}} {{.Size}}", check=False)
        if out.returncode != 0 or not out.stdout.strip():
            return None, None
        iid, _, size = out.stdout.strip().partition(" ")
        return iid, int(size) if size.isdigit() else None

    def _git(self, *args):
        _, out, _ = self.run(["git", "-C", str(self.repo), *args], capture=True, timeout=120)
        return out

    def build(self, cacheoff=False):
        """Builds the images when the cache misses. Returns {"spinup": rec, "spinup_cacheoff": rec or absent}."""
        if self.commit:
            self.key = f"{self.commit[:12]}-{self.engine().goarch}"
            for variant in ("spinup", "spinup_cacheoff")[:2 if cacheoff else 1]:
                tag = self.tag("cacheoff" if variant == "spinup_cacheoff" else None)
                if not self._cached(variant, tag):
                    raise ImageError("image", f"the image {tag} of night 1 is missing or changed",
                                     "a resume with another runner commit does not build images",
                                     f"resume with the commit {self.commit[:12]}, or start a new session")
        else:
            self.key = cache_key(self.repo, self._git, self.engine().goarch)
        env = build_env(self.repo, self.jobs)
        out = {"spinup": self._cacheon(env)}
        if cacheoff:
            try:
                out["spinup_cacheoff"] = self._cacheoff(env, out["spinup"])
            except (ImageError, HarnessError, lib.Failure) as err:
                # F15: a failed overlay build or docker build refuses the variant. The session goes on
                # (design section 3.3 item 7.8).
                check = getattr(err, "check", "build")
                self.out(f"spinup_cacheoff: not built ({check}): {err}")
                out["spinup_cacheoff"] = {"tag": None, "status": "not built", "check": check, "detail": str(err),
                                          "proof": {"passed": False, "check": check}}
        return out

    def _record_path(self, variant):
        return self.dir / f"{variant}.json"

    def _cached(self, variant, tag):
        path = self._record_path(variant)
        if not (self.dir / "done").exists() or not path.exists():
            return None
        iid, _ = self._image_id(tag)
        if iid is None:
            return None
        rec = json.loads(path.read_text())
        if rec.get("id") != iid:
            return None
        return rec

    def _cacheon(self, env):
        tag = self.tag()
        rec = self._cached("spinup", tag)
        if rec:
            self.out(f"spinup image: {tag} is current")
            return rec
        d = self.dir
        d.mkdir(parents=True, exist_ok=True)
        # F27: a cache miss rebuilds from nothing. The build is deterministic for one key, so the
        # old generated app, the binaries, and the records of this key can go (a pruned image, or a
        # stopped build). Only the directories of this key under the work directory are removed.
        (d / "done").unlink(missing_ok=True)
        for name in ("gen", "img", "img-cacheoff", "cacheoff"):
            shutil.rmtree(d / name, ignore_errors=True)
        for variant in ("spinup", "spinup_cacheoff"):
            self._record_path(variant).unlink(missing_ok=True)
        cli = d / "bin" / "spinup"
        self.out(f"spinup image: building the CLI, the app, and {tag} (GOFLAGS={env['GOFLAGS']})")
        self.run(["go", "build", "-o", str(cli), "./cmd/spinup"], cwd=self.repo, env=env, timeout=1200)
        gen = d / "gen"
        gen.mkdir(parents=True, exist_ok=True)
        shim = SimpleNamespace(cli=str(cli), resources=self.resources if self.resources is not None else lib.load_resources(),
                               cmd_env=lambda **kw: {**env, **{k: str(v) for k, v in kw.items()}})
        self.gen_app(shim, gen, modules=lib.APP_MODULES, api_only=False)
        rec = self._image(env, d / "img", tag, overlay=None)
        rec["cli"] = str(cli)
        self._record_path("spinup").write_text(json.dumps(rec, indent=1, sort_keys=True))
        (d / "done").write_text(self.key + "\n")
        return rec

    def _binary(self, env, img, overlay):
        img.mkdir(parents=True, exist_ok=True)
        argv = ["go", "build", "-trimpath", "-ldflags", "-s -w"]
        if overlay:
            argv += ["-overlay", str(overlay)]
        argv += ["-o", str(img / "api"), "./cmd/api"]
        self.run(argv, cwd=self.dir / "gen" / "app" / "api", env={**env, **build_env_for(self.engine())}, timeout=1800)
        check = fwlib.binary_check(img / "api", "spinup", self.engine())
        if check.status != "ok":
            raise ImageError("binary", "the spinup binary is wrong", check.detail, check.hint)
        return img / "api"

    def _image(self, env, img, tag, overlay, labels=()):
        binary = self._binary(env, img, overlay)
        argv = ["build", "-q", "--platform", self.engine().oci, "--label", f"fwbench.source={self.key}"]
        for label in labels:
            argv += ["--label", label]
        self.docker(*argv, "-t", tag, "-f", "-", str(img), input=DOCKERFILE, timeout=600)
        check = fwlib.image_check(self.docker, tag, "spinup", self.engine())
        if check.status != "ok":
            raise ImageError("image", f"the image {tag} is wrong", check.detail, check.hint)
        iid, size = self._image_id(tag)
        _, gov, _ = self.run(["go", "version"], env=env, capture=True, timeout=60)
        return {"tag": tag, "id": iid, "size_bytes": size, "binary": str(binary), "binary_sha256": sha256_file(binary),
                "go": gov.strip(), "key": self.key, "goarch": self.engine().goarch}

    def proof(self, env, control, full):
        """Runs the two go test runs of the proof. Returns the proof record."""
        rec = {"control": None, "patched": None, "passed": False}
        for name, overlay, want in (("control", control, "1"), ("patched", full, "0")):
            rc, so, se = self.run(["go", "test", "-count=1", "-overlay", str(overlay), "-run", "TestFwbenchCacheOff", "./auth"],
                                  cwd=self.repo / "kit", env={**env, "GOWORK": "off", "FWBENCH_WANT_ENTRIES": want},
                                  capture=True, check=False, timeout=900)
            rec[name] = "passed" if rc == 0 else "failed: " + " | ".join((so + se).strip().splitlines()[-3:])
            if rc != 0:
                raise ImageError(f"proof {name}", f"the cache-off proof ({name} run) failed", rec[name],
                                 "run the go test of spinupimg.py by hand in kit/ and read the output")
        rec["passed"] = True
        return rec

    def _cacheoff(self, env, cacheon):
        tag = self.tag("cacheoff")
        rec = self._cached("spinup_cacheoff", tag)
        if rec:
            self.out(f"spinup cache-off image: {tag} is current")
            return rec
        cdir = self.dir / "cacheoff"
        control, full, build = overlays(self.repo, cdir)
        proof = self.proof(env, control, full)
        rec = self._image(env, self.dir / "img-cacheoff", tag, build, labels=("fwbench.cacheoff_proof=passed",))
        if rec["binary_sha256"] == cacheon["binary_sha256"]:
            raise ImageError("binary hash", "the cache-off binary equals the cache-on binary",
                             "the overlay did not change the build, so the variant would measure the cache-on code",
                             "check that the generated go.mod replaces the kit with the local kit directory")
        proof["binary_differs"] = True
        rec["proof"] = proof
        self._record_path("spinup_cacheoff").write_text(json.dumps(rec, indent=1, sort_keys=True))
        return rec


def environ_jobs(default=2):
    try:
        return int(os.environ.get("FWBENCH_JOBS", default))
    except ValueError:
        return default
