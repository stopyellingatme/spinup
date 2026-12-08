"""The setup tools image fwbench-tools:local and the tools container (design section 3.4).

The image holds Python and the PostgreSQL client. The runner calls seed.py and conformance.py in a
one-shot container fwbench-tools on the system vCPUs, inside fwbench-net. The tools container never
runs during a measured window (ADR 0042 section 8.7.3).
"""

import tempfile
from pathlib import Path

from fw.harness import fwlib
from fw.harness.fwlib import DATA_MOUNT, NET, PREFIX, Check, HarnessError

HERE = Path(__file__).resolve().parent
DOCKERFILE = HERE / "tools.Dockerfile"
IMAGE = "fwbench-tools:local"
NAME = PREFIX + "tools"
PIN_KEY = "python"  # the Python service image of stackversions.yaml (the brief of unit RB)
LABEL = "fwbench.base"
PERF_MOUNT = "/perf"


def pin(path=None):
    """The image:tag@digest of the base image."""
    return fwlib.stack_image(PIN_KEY, path, label="Python (tools image)")


def build_argv(ref, context, platform=None):
    argv = ["build", "--build-arg", f"PYTHON_IMAGE={ref}", "--label", f"{LABEL}={ref}", "-t", IMAGE, "-f", "-",
            str(context)]
    if platform is not None:  # the image must match the engine architecture (D1)
        argv[1:1] = ["--platform", platform.oci]
    return argv


def build_image(docker, ref, force=False, out=print, platform=None):
    """Builds fwbench-tools:local from the pin. This is the only runner call that can pull an image.

    `platform` (a fwlib.Platform) selects the architecture. With none, Docker uses its own default.
    """
    if not force:
        label = image_label(docker)
        if label == ref:
            out(f"tools image: {IMAGE} is current ({ref})")
            return False
    with tempfile.TemporaryDirectory(prefix="fwbench-tools-") as empty:
        docker(*build_argv(ref, empty, platform), input=DOCKERFILE.read_text(), timeout=1800)
    out(f"tools image: built {IMAGE} from {ref}")
    return True


def image_label(docker):
    out = docker("image", "inspect", IMAGE, "--format", "{{index .Config.Labels \"" + LABEL + "\"}}", check=False)
    return out.stdout.strip() if out.returncode == 0 else None


def check_image(docker, ref, platform=None):
    """The preflight checks of the tools image. Returns (checks, record). `platform` is the engine platform."""
    checks = [fwlib.image_check(docker, IMAGE, "tools", platform)]
    record = {"id": None, "base": ref, "psql_tools": None}
    if checks[0].status == "fail":
        if image_label(docker) is None:
            checks[0].hint = "run 'fwbench.py tools-image' one time (it needs the network)"
        else:  # the image exists, so it has the wrong architecture. Build it again for this engine.
            checks[0].hint = "run 'fwbench.py tools-image --force' to build it for the architecture of this engine"
        return checks, record
    label = image_label(docker)
    if label != ref:
        checks.append(Check("tools base", "fail", f"{IMAGE} was built from {label or 'an unknown base'}, and the pin is {ref}",
                            "run 'fwbench.py tools-image --force' to build it from the current pin"))
    else:
        checks.append(Check("tools base", "ok", ref))
    record["id"] = docker("image", "inspect", IMAGE, "--format", "{{.Id}}", check=False).stdout.strip() or None
    docker("rm", "-f", NAME + "-v", check=False)
    version = docker("run", "--rm", "--pull=never", "--name", NAME + "-v", IMAGE, "psql", "--version", check=False)
    record["psql_tools"] = version.stdout.strip() or None
    return checks, record


class Tools:
    """Runs a dataset tool in the tools container."""

    def __init__(self, docker, repo, work, system_cpus):
        self.docker = docker
        self.perf = Path(repo) / "scripts" / "perf"
        self.data = Path(work) / "data"
        self.cpuset = fwlib.cpuset_str(system_cpus)

    def argv(self, script, args):
        if script not in ("seed", "conformance"):
            raise HarnessError(f"unknown tool {script}", "the tools container runs seed or conformance",
                               "call Tools.run with 'seed' or 'conformance'")
        return ["run", "--rm", "--pull=never", "--name", NAME, "--network", NET, f"--cpuset-cpus={self.cpuset}",
                "--memory=512m", "-v", f"{self.perf}:{PERF_MOUNT}:ro", "-v", f"{self.data}:{DATA_MOUNT}", IMAGE,
                "python3", "-I", "-B", f"{PERF_MOUNT}/fw/dataset/{script}.py", *[str(a) for a in args]]

    def run(self, script, args, timeout=1800):
        """Runs the tool. Returns the fwlib.Result (the caller reads the exit code)."""
        self.data.mkdir(parents=True, exist_ok=True)
        self.docker("rm", "-f", NAME, check=False)
        return self.docker(*self.argv(script, args), check=False, timeout=timeout)

    def must(self, script, args, what, timeout=1800):
        """Runs the tool and raises HarnessError on a non-zero exit."""
        out = self.run(script, args, timeout)
        if out.returncode != 0:
            tail = (out.stderr or out.stdout).strip().splitlines()[-3:] or ["no output"]
            raise HarnessError(f"{what} failed (exit {out.returncode})", " | ".join(tail),
                               f"read the output, then run 'docker run ... {IMAGE} python3 -I -B "
                               f"{PERF_MOUNT}/fw/dataset/{script}.py' by hand")
        return out
