---
title: Framework benchmark harness
parent: Contributing
nav_order: 21
---

# Framework benchmark harness

The harness starts the container topology of the framework comparison (epic 79, ADR 0042).
It also proves that the CPU limits hold and that the machine is quiet.
Use it before every session that measures a framework on one core (T1) or on two cores (T2).

<!-- doctest: skip -->
```console
$ python3 -I scripts/perf/fw/harness/topology.py up t1
$ python3 -I scripts/perf/fw/harness/topology.py verify
$ python3 -I scripts/perf/fw/harness/topology.py down
```

## How it works

The Docker host runs all containers. On macOS, Docker Desktop runs them in one Linux VM with 10 vCPUs.
On a native Linux host, the host kernel runs them and there is no VM (see "Linux host").
The vCPU count is the `NCPU` value of `docker info`.
The harness does not use `--cpus`. It gives each role its own vCPUs with `--cpuset-cpus`.
No container publishes a port. PostgreSQL, the app, the load generator, and the probe use the network `fwbench-net`.
The monitor and the burn container have no network. The calibration containers use the default network and open no port.
All names start with `fwbench-`.

The harness has no image to download.
It builds three static programs for the engine architecture (linux/arm64 or linux/amd64) and mounts them in the PostgreSQL image with `--entrypoint`.
The programs are `calib` (`scripts/perf/fw/calib`), `monitor` (`scripts/perf/fw/harness/monitor`), and the load generator (`scripts/perf/loadgen`).
A run never pulls an image. Every `docker run` has `--pull=never`.

| Role | Container | vCPUs |
|---|---|---|
| PostgreSQL | `fwbench-pg` | the PostgreSQL pool, `--memory=2g` |
| App (optional) | `fwbench-app` | one vCPU (T1) or two vCPUs (T2) of the app pool, `--memory=2g --memory-swap=2g` |
| Load generator | `fwbench-lg` | the load generator pool, `--memory=1g` |
| Monitor | `fwbench-monitor` | the system vCPUs, `--cgroupns=host`, `/sys/fs/cgroup` read-only |
| Probe | `fwbench-probe` | the system vCPUs |

PostgreSQL has the image and the digest of `internal/stackversions/stackversions.yaml`.
It starts with `shared_preload_libraries=pg_stat_statements`, `pg_stat_statements.track=all`, and `pg_stat_statements.track_utility=on`. All other settings stay at the defaults of the image (ADR 0042, section 8.3).
The harness creates the extension `pg_stat_statements` in the databases `postgres` and `template1`.
Each new database has the extension.

## Prepare the machine

This section is for macOS. For a Linux host, read "Linux host" below.

These steps are manual. The harness checks only some of them.
Do them once for each session. A headline run needs all of them.

1. Connect the power adapter. The preflight fails on battery power.
2. Turn Low Power Mode off. Use System Settings, Battery. The preflight reads `pmset -g`. It accepts the key `powermode` (value 1 is Low Power Mode) and the older key `lowpowermode`.
3. Start `caffeinate -dimsu` in a separate terminal. Keep it open for the whole session. The preflight looks for the process.
4. Turn Spotlight indexing off for the build directory and the data directory. Use System Settings, Siri and Spotlight, or `sudo mdutil -i off <volume>`.
5. Turn Time Machine off for the session.
6. Turn automatic updates off. Use System Settings, General, Software Update.
7. Close other applications. The load gate fails when the host stays busy.
8. Stop all containers that are not part of the study. Use `docker ps` to list them.
9. Optional: run `sudo powermetrics --samplers cpu_power,thermal -i 1000 -n 600 > powermetrics.txt` in another terminal during a window. Keep the file with the result. The harness does not need it.

The test database of the owner (`spinup-orch-pg`) runs on this machine.
The harness refuses to start while it runs.
Stop it with `docker stop spinup-orch-pg` and start it again after the session.

If a container cannot share the measured vCPUs, you can keep it with `--allow-container NAME`.
The container still takes memory and host CPU. `verify` fails the session unless `--relaxed` is set, so a headline run cannot use the option.
The harness writes the names in `session.json`, so a report can label the run.

## Start a topology

`up` does these steps in order:

1. It refuses to start when another container runs. It prints the names, and it names `spinup-orch-pg` when that container runs.
2. It runs the preflight and stops on a failed check.
3. It builds `calib`, `monitor`, and `loadgen` in the work directory. The `GOARCH` value comes from the engine architecture. The harness rebuilds a binary of the wrong ELF machine type.
4. It calibrates all vCPUs and assigns the roles. The calibration refuses to run when another container runs.
5. It drops the page cache of the Docker host from a privileged helper on the system vCPUs. On Linux this is the page cache of the host.
6. It creates the network, starts PostgreSQL, the monitor, the probe, and the load generator, and starts the app when you give `--app-image`.

If a step fails, the command removes the containers that it started.

<!-- doctest: skip -->
```console
$ python3 -I scripts/perf/fw/harness/topology.py up t2 \
    --app-image myapp:bench --app-binary build/api --app-env GOMAXPROCS=2 -- /api
...
up: T2, app vCPUs 1-2, PostgreSQL 3-5, load generator 6-8, system 0,9
```

| Option | Meaning |
|---|---|
| `t1`, `t2` | One core or two cores for the app |
| `--app-image IMAGE` | Start the app container. Without it, only the infrastructure starts |
| `--app-binary PATH` | The main binary on the host. The preflight checks that its ELF machine type matches the engine architecture (AArch64 or x86-64) |
| `--app-env KEY=VALUE` | An environment variable of the app (repeatable). The harness never guesses `GOMAXPROCS` or worker counts |
| `--repeat N` | For T1, the app vCPU alternates between the two app vCPUs for each repeat |
| `--allow-container NAME` | Keep a known container (repeatable). `verify` fails a session that uses it, unless `--relaxed` is set |
| `--smoke` | A test run on a small host. Needs at least 4 vCPUs. See "Smoke mode". Never a headline run |
| `--relaxed` | A failed host state check (power, Low Power Mode, caffeinate, thermal) is a warning. Not for a headline run |
| `--reuse-layout` | Load the layout of the last calibration, only for the same VM vCPU count. Without it, `up` calibrates in each session |
| `--work DIR` | The work directory (before the command). The default is `fwbench` in the temporary directory |

The work directory holds `bin/` (the static programs), `layout.json` (the calibration and the roles), `session.json`, and `preflight.json`.
On macOS, the directory must be one that Docker Desktop shares with the VM. The default is below `/private`, which it shares.
On Linux, do not use a `tmpfs` directory. Some Debian hosts mount `/tmp` as `tmpfs`.

## Calibrate the vCPUs

The M1 Max has 8 performance cores and 2 efficiency cores, and macOS has no affinity API.
So the 10 vCPUs do not have the same speed.
On a Linux host, the harness also reads `topology/thread_siblings_list` in sysfs to find vCPUs that share a physical core (SMT).
The loop timing does not find them. If the sysfs files are missing, each vCPU counts as its own group and the harness reports no pair.
`calib` runs a fixed integer loop of about 1 second in one container for each vCPU.
It runs the loop 5 times for each vCPU and keeps the median.

<!-- doctest: skip -->
```console
$ python3 -I scripts/perf/fw/harness/topology.py calib
calibration: 10 vCPUs, 5 runs each, one vCPU at a time
  vCPU 0:    831.0 ms  system
  vCPU 1:    786.8 ms  app
...
```

The rules are these:

- vCPU 0 and the slowest other vCPU form the system role. The monitor and the probe run there.
- A vCPU that is more than 5 percent slower than the median of all vCPUs does not enter a pool.
- If more than 2 vCPUs fail, the command stops. On macOS it prints the fallback: Docker Desktop with 8 vCPUs. On Linux it tells you to use a host with at least 8 logical CPUs, or to pass `--smoke`.
- The pools take the remaining vCPUs in index order. The app gets 2 vCPUs. PostgreSQL gets 3 vCPUs and the load generator gets 3 vCPUs. A failed vCPU reduces the load generator first. PostgreSQL keeps at least 2 vCPUs.

Before and after each window, the runner calls `Topology.window_calibration()`.
It runs a short calibration on the pool vCPUs and returns the vCPUs that differ by more than 5 percent from the session start.
The runner rejects the window when the list is not empty.

## Verify the limits

`verify` needs a running topology. It checks four things:

1. The effective cpuset of the app container, read by the monitor. A `docker exec` into the app container is never used.
2. A burn in a container with the same cpuset. The burn runs 4 threads. It must use 100 percent of N cores and not more (95 to 105 percent). It also prints `nproc` and `cpuset.cpus.effective` as the burn sees them.
3. The non-app share of busy time on the app vCPUs. The monitor reads `/proc/stat` (user, system, irq, and softirq) and the `usage_usec` of the cgroup. The share must be below 5 percent.
4. The calibration spread of the pool vCPUs against the session start. No vCPU may change by more than 5 percent.

<!-- doctest: skip -->
```console
$ python3 -I scripts/perf/fw/harness/topology.py verify
[ok  ] nproc 2 (expected 2)
[ok  ] cpuset.cpus.effective 2-3 (expected 2-3)
[ok  ] 4 thread burn used 2.00 cores of 2 (100 percent)
[ok  ] non-app share of busy time on vCPUs 2-3: 0.8 percent (limit 5), irq and softirq ticks 3 of 402
[ok  ] calibration of the pool vCPUs: spread 1.1 percent, largest change from the session start 0.9 percent (limit 5)
```

The command exits 1 when a check fails.
Run `verify` when the app is idle, because the burn uses the app vCPUs.

## The monitor

The monitor container reads the cgroup files of all containers and the CPU counters of the Docker host (the VM on macOS).
It prints one JSON line each second with `docker logs` as the transport.
The time of each line is the clock of the Docker host kernel, the same clock as the load generator.
A line has `cpu.stat`, `memory.current`, `memory.peak`, `memory.stat` (anon, shmem, file), and `cpuset.cpus.effective` for each container.
It also has the counters of each vCPU from `/proc/stat`, with irq and softirq.

If the kernel has no `memory.peak`, the line has `mem_max_sampled`.
This is the maximum of a sampler that reads `memory.current` every 100 ms.
The preflight tells which case you have.

The runner reads the lines after the window with `docker logs`.
The load generator writes `start_ns` and `end_ns` in its JSON result. They are the Unix time in nanoseconds of the measured window, on the clock of the Docker host kernel.
The window starts after the warm-up, so the runner never counts the lines of the warm-up.
The runner selects the lines inside this window.
The functions `inner_samples`, `non_app_share`, and `cgroup_cores` in `fwlib.py` do this.
No process starts in a measured container during a window.

The monitor also has a `probe` mode. It calls a URL with a new connection every 2 ms and prints the time of the first 200.
Run it in the probe container: `docker exec fwbench-probe /fwbin/monitor probe -url http://fwbench-app:8080/healthz -interval 2ms`.

## Check the host

The preflight records `docker info` (CPUs, memory, server version), the VM manager, the macOS version, the power source, Low Power Mode, the thermal state, and `caffeinate`.
It checks that each image has the engine architecture (`docker image inspect`) and that the main binary of the app is an ELF file for the same architecture.
The check "engine architecture" passes for amd64 and arm64.
On macOS it still fails for any value other than arm64.
On Linux, the preflight records other values instead of the VM and macOS values (see "Linux host").
It checks that the kernel has `memory.peak`.

<!-- doctest: skip -->
```console
$ python3 -I scripts/perf/fw/harness/topology.py preflight
[ok  ] docker: server 27.4.0, Docker Desktop, kernel 6.10.14-linuxkit, 10 vCPUs, 12.16 GiB
[ok  ] power: power adapter connected
...
[ok  ] memory.peak: the kernel of the VM has memory.peak
```

The host noise sampler measures the host CPU outside the Docker VM. This text is for macOS. On Linux, see "Linux host".
It runs `top -l 2 -s 1`, reads the second sample (one second of each process), and adds the CPU of all processes.
It leaves out the VM process (`com.apple.Virtualization.VirtualMachine`, set by `--vm-process`), `top`, and the harness itself.
The sum is divided by the number of host cores. The result is a percentage of the whole host.
The processes of Docker Desktop on the host (`com.docker.backend`) are counted. They are host noise.

- Window rule: the window fails when 3 samples in a row (3 seconds) are above 10 percent. The function is `NoiseSampler`, and `noise_violation` holds the rule.
- Load gate: the gate opens when the host stays at or below 10 percent for 10 seconds. It waits for at most 15 minutes and then fails. The command is `gate`.

<!-- doctest: skip -->
```console
$ python3 -I scripts/perf/fw/harness/topology.py gate
load gate: host CPU 14.2 percent (limit 10)
load gate open after 31 s
$ python3 -I scripts/perf/fw/harness/topology.py noise --seconds 10
```

## Linux host

The runner works on a native Linux host with Docker Engine. The host can be amd64 or arm64.
There is no VM. The host kernel is the measured kernel, and the `--cpuset-cpus` numbers are real CPU numbers.
The runner never calls `sudo`. It prints the `sudo` command in a `Try:` line when you must run one.

Requirements:

- Docker Engine, and your user is in the `docker` group.
- Go 1.27.5 on `PATH`. The harness builds its programs with `GOARCH` set to the engine architecture.
- python3 3.13 or newer.
- cgroup v2. The systemd driver and the cgroupfs driver both work.
- The images, pulled once with network access: PostgreSQL (the image of `stackversions.yaml`), Nginx, and the tools image (`fwbench.py tools-image`). A run never pulls an image.
- At least 8 logical CPUs for a headline run. Use `--smoke` for fewer (see "Smoke mode").

Prepare the host:

1. Set the governor `performance` on every CPU: `sudo cpupower frequency-set -g performance`. The preflight check "cpu governor" fails for any other value. If the host has no `cpufreq` directory, the check says "no cpufreq" and passes.
2. Connect AC power on a laptop. The check "power" fails on battery. A host with no battery passes with "no battery".
3. Check SMT. The preflight records `/sys/devices/system/cpu/smt/active` and the thread siblings. It warns when SMT is on. A headline run needs roles on whole physical cores.
4. Stop all containers that are not part of the study.
5. Stop timers and other jobs that use the CPU during a session. Use `systemctl list-timers` to find them.

The preflight records the kernel, the CPU model, SMT, the siblings, the governors, the power source, and the highest thermal zone in degrees Celsius.
It does not check the temperature.

The noise sampler reads `/proc/stat` twice, 1 second apart.
It subtracts the CPU time (`usage_usec` of `cpu.stat`) of the running `fwbench-` containers.
So the load of the benchmark does not count as noise.
The `--vm-process` option has no effect on Linux.
The clock rule is the same as on macOS. Every time stamp comes from the clock of the host kernel, the same clock as the load generator.

### Smoke mode

Pass `--smoke` to `fwbench.py run` and to the commands `preflight`, `calib`, and `up`.
The runner never chooses smoke mode by itself.

- The host needs at least 4 vCPUs for T1 and at least 6 for T2. If it has fewer, the session refuses to start and the `Try:` line names `--cores 1`.
- The system role has vCPU 0. The app has 1 vCPU (T1) or 2 vCPUs (T2). PostgreSQL and the load generator share the rest. Each has at least 1 vCPU.
- A vCPU that is more than 15 percent slower than the median does not enter a pool. The tolerance is 15 percent, not 5 percent. The layout records it.
- Smoke mode implies `--relaxed` and the quick profile.
- On an SMT host, some roles share a physical core. The runner prints one warning for each pair, and `layout.json` lists the pairs.
- The result file has `"smoke": true`. The Markdown report starts with the line `SMOKE RUN: not a headline run. These numbers are not comparable with any other run.`
- `fwbench.py baseline` refuses a smoke result. `fwbench.py check` prints the smoke state.

A smoke run checks the pipeline. It does not measure a framework.
Do not publish a smoke number. Do not compare a smoke number with a number from a Mac.

## Run the load generator

`lg` runs the load generator in its container. The load generator talks to the app by its network name.

<!-- doctest: skip -->
```console
$ python3 -I scripts/perf/fw/harness/topology.py lg -- -url http://fwbench-app:8080/healthz -c 64 -warmup 5s -d 20s
```

The command prints the JSON result of the load generator. It returns the exit code of the load generator.
If the run has errors or an overload, the exit code is 1, and the JSON still shows the failed window.

## Stop a topology

`down` removes the containers with the prefix `fwbench-` and the network `fwbench-net`.
It removes nothing else. It leaves no container behind.

<!-- doctest: skip -->
```console
$ python3 -I scripts/perf/fw/harness/topology.py down
down: removed 4 containers (fwbench-lg, fwbench-probe, fwbench-monitor, fwbench-pg) and the network fwbench-net
```

## Run a session

`scripts/perf/fw/runner/fwbench.py` runs one full session of ADR 0042. It starts the topology, seeds each framework, runs the conformance check, measures the windows in a fixed order, and writes a result JSON file with a Markdown report.
The runner starts and stops only `fwbench-` containers. It removes them on every exit path, also after an error or Ctrl-C.

Before the first session, build the setup tools image one time. This step needs the network. The runner never pulls an image after this step.

<!-- doctest: skip -->
```console
$ python3 -I -B scripts/perf/fw/runner/fwbench.py tools-image
tools image: built fwbench-tools:local from python:3.15.2-slim-trixie@sha256:...
```

`plan` prints the order of a session from a seed. It needs no Docker. A session uses the first 8 hex digits of the repository commit as its seed.
The doc test sets `SPINUP_KIT_REPLACE` to the `kit` directory of this repository, so the command finds the runner.

```console
$ python3 -I -B "$SPINUP_KIT_REPLACE/../scripts/perf/fw/runner/fwbench.py" plan --seed 105622ff --quick
seed 105622ff, digest 960d14ce416bbb17
rate 1: spinup c2, spinup_cacheoff c2, spinup c1, spinup_cacheoff c1
measured 1: spinup c2, spinup_cacheoff c1, spinup c1, spinup_cacheoff c2
...
```

A quick session is a development check, not a measurement. It runs one repeat at short windows, and it takes about 45 minutes.
If other containers run on the machine, name each one with `--allow-container`. A glob such as `fwdev-*` also works.

<!-- doctest: skip -->
```console
$ python3 -I -B scripts/perf/fw/runner/fwbench.py run --quick --frameworks spinup --cores 1,2 \
    --allow-container spinup-orch-pg --out /tmp/quick.json
$ python3 -I -B scripts/perf/fw/runner/fwbench.py check /tmp/quick.json
ok: session result, status complete, frameworks: spinup ok, w3: run
```

A full session measures `spinup` and `spinup_cacheoff` at 1 and 2 cores. Descriptors of other frameworks come from a checkout of `stopyellingatme/spinup-framework-bench`. Pass the checkout with `--apps-dir`.

### Knobs and winners

`run` applies the winner point for each framework and core count.
The descriptor names the point in `winner[cores].point`.
The point supplies its knobs and connection count from `sweep[cores]`.
Precheck, anchors, rate repeats, measured repeats, sustainable steps, starts, and W3 use these knobs.
Each later night uses the same choice.

Pass `--default-knobs` to measure the descriptor knobs instead.
This option ignores every winner and reproduces the knob choice of session 3.
The result records the choice in `meta.knobs` as `winner` or `default`.
Each core record stores the applied point, knobs, connection count, and source in `applied`.
The report shows these settings under "Pool and knobs".

If a pair has no winner, `run` uses the descriptor knobs and adds `no sweep winner` to its rows.
A descriptor can supply a label that starts with `no sweep`, such as `no sweep (control)`.
The runner keeps that label and adds no second label for the missing winner.
With `--default-knobs`, the runner adds no label for a missing winner.

The descriptor `spinup_cacheoff` has the winner points of `spinup` (`c10g` and `c40g`), so the two rows differ only in the session cache (ADR 0042 section 17). Its winner has no saturation, so it gets no winner check.

### Winner check

The runner checks winners once, immediately after the rates freeze.
The check uses closed W2 saturation windows from the rate repeats.
It uses only kept windows and computes their median for each framework and core count.
It compares each framework with `spinup` at the same core count.

The owner selected this rule on 2026-12-11:

| Value | Formula |
|---|---|
| Reference ratio | `F.winner[c].saturation / spinup.winner[c].saturation` from the descriptors |
| Main ratio | The median W2 saturation of F divided by the median W2 saturation of `spinup` |
| Difference | `abs(main_ratio - ref_ratio) / ref_ratio` |
| Pass | The difference is at most `0.05` |

A failed check adds `winner check failed` to the rows for that framework and core count.
It does not stop the session.
The result stores the check in `winner_check`.
The report shows the point, ratios, difference, and outcome.
A label note gives the outcome on the night when the rates freeze.
Later nights retain the result and do not repeat the check.

The runner records a reason and adds no failure label in these cases:

- The framework is `spinup`, the reference for the ratio.
- The framework has no winner for the core count.
- The winner has no saturation value.
- The session does not include `spinup`.
- The `spinup` winner has no saturation value for the core count.
- The framework or `spinup` has no kept W2 saturation window.
- The session uses `--default-knobs` or `--skip winner`.

`--skip winner` skips only the check. The run still applies winner knobs.

### Session commands

<!-- doctest: skip -->
```console
$ python3 -I -B scripts/perf/fw/runner/fwbench.py run --apps-dir ../spinup-framework-bench \
    --frameworks spinup,spinup_cacheoff,gonet
$ python3 -I -B scripts/perf/fw/runner/fwbench.py report perf/results/frameworks/<stamp>.json
$ python3 -I -B scripts/perf/fw/runner/fwbench.py baseline perf/results/frameworks/<stamp>.json
```

The other commands:

| Command | What it does |
|---|---|
| `build-spinup [--variant cacheoff]` | Builds `fwbench-spinup:<key>`. With `--variant cacheoff`, it also builds the cache-off image and its proof. |
| `sweep --framework <id>` | Runs the tuning sweep of ADR 0042 section 16 for one framework. |
| `down` | Removes every `fwbench-` container and the network `fwbench-net`. |

`sweep` takes `--reference-expect <file>` as `run` does. Use it for a framework that is not the reference. The score of a sweep point is its sustainable rate (ADR 0042 section 16.4). Each point gets one W2 saturation window, then the sustainable steps with the knobs of the point.
The sweep ignores descriptor winners and measures each explicit point.

`sweep` also takes `--step-rates R1,R2,...`. With this option, every point uses these fixed rates for its sustainable steps. Without it, the steps are percentages of the own saturation of the point.

- Pass 1 to 12 positive whole numbers in requests for each second. The numbers must be in strictly ascending order.
- The runner runs the steps in order. It stops the point at the first step that fails, as it does without the option.
- Each point still runs its W2 saturation window first. Each step records the share of that saturation in `pct`, rounded to 1 decimal. A step with a fixed rate has `fixed` set to true.
- A fixed step has the window name `sustain_r<rate>` and the retry key part `r<rate>`. It cannot collide with a percentage step.
- The result records the option in `meta.step_rates`. The value is `null` when the option is not used. Old results have no such key, and `check` accepts them.
- `run` does not take this option.

A fixed-rate step is a pilot tool. It is not part of the score rule of ADR 0042 section 16. A sweep with `--step-rates` gives no headline winner, and the report says so on the winner line.

```
$ python3 -I -B scripts/perf/fw/runner/fwbench.py sweep --framework <id> --step-rates 600,912,1200
```

### How the runner handles a failure

- The runner removes containers only after the busy check passed. Before that check, an error or Ctrl-C removes only the containers that this session made. The containers of another session stay.
- The latency rule alone judges a sustainable step: p99 under 100 ms, zero errors, and no overload.
- If a sustainable step gets a noise, gate, harness, or window mark in a quick session, the step keeps its mark. The sweep goes on.
- If a sustainable step gets such a mark in a full session, the step runs again. After 3 reruns, the unit defers. The standalone sweep command retains its rule stop.
- Each step keeps its full window record and its dropped attempts. The refusals of `check` see every mark.
- An R1 idle wait that times out is a noise failure. It follows the same rules as a noise mark.
- Memory and app failures use the repeat budget. Noise, harness, and window failures use the window budget.
- A failed cache-off build refuses the `spinup_cacheoff` variant. The session goes on without it.
- A failed setup also stops each framework that seeds from it (`seed_from`).

### Counters and W3

- The saturation req/s counts only the good answers: requests minus errors, divided by the duration. The result keeps the rate of all answers in `answers_rps`. The report shows the error counts.
- PostgreSQL 15 and later publishes the transaction and WAL counters of an idle backend up to 10 s late. The runner waits 11 s after each window before it reads them. The first window after a warm-up waits until 11 s have passed since the warm-up.
- W3 run (b) has one repeat for each measured repeat: 5 in a full session, 1 in a quick session. Each repeat gets a new container and a restore of `run_db`.
- spinup sheds sign-ins with 503 when its hash slots are full. That is by design. The W3 table shows the good sign-ins and the shed 503 answers in different columns.

The exit code is 0 for a complete session and 3 when one framework stopped. It is 1 for an error, a stopped session, or a container left after the cleanup. After a signal, the exit code is 128 plus the signal number.

## Multi-night sessions

A full session needs 30 to 60 hours. One night gives 8 to 10 hours. A multi-night session is one session in several windows of time.
The result file is the only checkpoint. Each night resumes the same plan, the same seed, and the same frozen rates.
ADR 0042 Amendment B defines the rules. The owner accepted it on 2026-12-09.

### Night 1

Start night 1 as a normal run. Add `--deadline` and `--anchors`. The runner never starts a unit that cannot end before the deadline.
Name the anchor frameworks in `--anchors`. Each id must be in `--frameworks`. You cannot change `--anchors` on a later night.

<!-- doctest: skip -->
```console
$ python3 -I -B scripts/perf/fw/runner/fwbench.py run --apps-dir ../spinup-framework-bench \
    --frameworks spinup,spinup_cacheoff,django --anchors spinup,django \
    --deadline 07:30 --pause-container other-app --out /tmp/session.json
paused: 41 units ran tonight, and 52 of 118 units of the plan are done (deadline ...).
Try: python3 -I -B scripts/perf/fw/runner/fwbench.py run --resume /tmp/session.json --deadline HH:MM
```

### Later nights

Resume with the partial file and a new deadline. The runner reads the other flags from the file of night 1.

<!-- doctest: skip -->
```console
$ python3 -I -B scripts/perf/fw/runner/fwbench.py run --resume /tmp/session.json --deadline 07:30 \
    --pause-container other-app
```

A resume accepts `--deadline`, `--work`, `--apps-dir`, `--jobs`, `--vm-process`, `--allow-container`, and `--pause-container`.
It also accepts `--default-knobs` when the stored choice is `default`.
Without that flag, the stored choice still applies.
A conflicting choice stops the command with a `Try:` line.
Any other flag stops the command with a `Try:` line. Each night does these steps in order:

1. The runner checks that the machine, the harness commit, the images, and the profile have not changed.
2. The runner calibrates the pool vCPUs against night 1. It retries for at most 10 minutes. After that, it refuses the night.
3. The runner starts the topology, seeds the dataset, and runs the conformance check.
4. The runner runs the anchors.
5. The runner runs the units of the plan that have no record.

### The deadline

`--deadline` takes one of these forms.

| Form | Meaning |
|---|---|
| `07:30` | The next local time that is after now |
| `2026-12-09T07:30` | An ISO time. A time without an offset is local time |
| `+9h` or `+30m` | A time from now |

The runner stops with an error when fewer than 30 minutes remain before the deadline. A unit starts only if its estimate plus 5 minutes ends before the deadline.
The estimate is 1.25 times the longest time that the runner saw for the same kind of unit. Before the first observation, it is a fixed upper bound.
If a unit takes longer than its estimate, the runner does not stop it. The next check pauses the session.

### Anchors

The anchors are the frameworks that you name in `--anchors`. Each night, each anchor framework runs one closed-window repeat for each core count.
The runner keeps the anchors apart from the headline rows. The report shows them in the section "Anchors between nights".
They show a night effect for the anchor frameworks only. They correct no other row.

### Pause other containers

`--pause-container NAME` repeats. Before the preflight, the runner runs `docker stop NAME` for each named container that runs.
At the end of the run, the runner runs `docker start NAME` for each container that it stopped. This happens after a pause, an error, a stop, and a signal.
If a named container does not exist, the command fails with a `Try:` line. If a container does not start again, the exit code is 1, and the message names the container.
The night record in the result file lists the names.

### Status of a session

| Status | Meaning | Can it resume? |
|---|---|---|
| `paused` | The next unit did not fit before the deadline. The exit code is 4. | Yes |
| `interrupted` | A signal or a crash ended the session | Yes |
| `running` | The runner did not end cleanly. A resume closes the open night as `interrupted`. | Yes |
| `stopped` | A rule stopped the session (ADR 0042 15.4) | No |
| `complete` | Every unit has a record | No |

A night can also have the status `refused`. The runner refuses a night when the calibration fails, when a check of the machine fails, or when a framework that was ok fails its setup.
A refused night changes no data. You can resume the session again.

`check` shows the number of nights and the units that are left for a paused result.

<!-- doctest: skip -->
```console
$ python3 -I -B scripts/perf/fw/runner/fwbench.py check /tmp/session.json
ok: session result, status paused, night 2, 14 units left, frameworks: django ok, spinup ok, spinup_cacheoff ok, w3: not run
nights: 2
smoke: no
```

A report of a paused file starts with `PARTIAL RESULT`. Do not publish it.
The baseline command refuses a multi-night result when a night has a difference of more than 5 percent in an anchor, a dirty tree, a changed harness commit, or a calibration that failed.
It also refuses a multi-night result without anchors.

### Nightly checklist

Do these steps before each night.

- [ ] Connect the power adapter.
- [ ] Turn Low Power Mode off.
- [ ] Use the same fan setting and the same thermal setting every night.
- [ ] Stop other heavy work on the machine.
- [ ] Pause other containers with `--pause-container`.
- [ ] Keep Docker Desktop running. Do not restart it during a night.

## Tests

The unit tests use a fake docker command. They need no Docker.
Set `FWBENCH_DOCKER` to use another docker command, for example a wrapper.

<!-- doctest: skip -->
```console
$ python3 -I -B -m unittest discover -s scripts/perf -p 'test_*.py'
$ go test ./scripts/perf/fw/...
```

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `the topology does not start: other containers run` | A container that is not ours runs | Stop the container, or use `--allow-container` for a test run |
| `the topology is already up` | `fwbench-` containers exist | Run `down` |
| `image postgres` fails: not in the local image store | The harness never pulls | Run `docker pull` for the image of `stackversions.yaml` before the session |
| `N vCPUs differ by more than 5 percent` | The vCPUs have different speeds | Close other applications and run `calib` again. On macOS, use Docker Desktop with 8 vCPUs. On Linux, use a host with at least 8 logical CPUs, or pass `--smoke` |
| `cpu governor` fails (Linux) | The governor is not `performance` | Run `sudo cpupower frequency-set -g performance` |
| `image ... platform` or `binary ... ELF` fails | The image or binary has another architecture than the engine | Run `docker pull --platform <oci>`, or build with `GOARCH=<goarch>` |
| `the load gate did not open` | The host stays busy | Find the process with `top -o cpu` (macOS) or `top -o %CPU` (Linux) and close it |
| `calibration of the pool vCPUs` fails in `verify` | Another process used the host | Wait for a quiet host and run `verify` again |

## See also

- [Performance loop](performance.md)
- ADR 0042, the benchmark contract (`docs/adr/0042-framework-comparison.md`)

## Deferred units and reused rates

Noise and harness failures defer a unit after its reruns end. The runner retains dropped records and publishes no partial unit.
At the phase end, the runner retries deferred units once with fresh budgets. A resume also refreshes only deferred budgets.
After the fourth deferral, a measured, sustainable, starts, or W3 unit runs only at the end of its phase, one time for each night.
In the rate phase and for the anchors, the fourth deferral pauses the night with exit 4. A resume can retry the unit after this limit.
The dial failures of all attempts of a unit count for the label `dial limit`. A deferral does not set this count back.
Four consecutive deferrals also pause the night with exit 4.

Precheck skips the cool-down and retains conformance. Each measured cool-down remembers recovery separately for each pool vCPU.
Later passes calibrate only unrecovered vCPUs. A strict timeout immediately defers the unit and retains the partial data as dropped.
A PostgreSQL idle timeout during precheck pauses the night after its reruns end. Quick mode continues after a cool-down timeout.
The report shows the cool-down seconds, passes, and timeouts.

Pending deferrals also pause the night at its end. The report lists deferred units and their reasons.

Use `--rates-from` for a new full session with compatible frozen rates from an unfinished session.
The runner checks the machine, descriptors, dataset, rate settings, and commit diff.
The new session keeps the vCPU roles of the source session and calibrates all vCPUs again.
If a pool vCPU remains beyond the source tolerance after the same retries as a resume night, the runner refuses the night.
Use a clean tree. The commit diff may contain only runner paths and documentation paths.

<!-- doctest: skip -->
```console
$ python3 -I -B scripts/perf/fw/runner/fwbench.py run --rates-from stopped.json --rate-a rate-a.json --out retry.json
```

Do not combine `--rates-from` with `--resume`, `--quick`, or `--smoke`. The new session imports only the rate measurements.
