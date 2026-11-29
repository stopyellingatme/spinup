---
title: Long fuzz runs
parent: Contributing
nav_order: 22
---

# Long fuzz runs

The script `scripts/fuzz-long.sh` fuzzes every Go fuzz target for hours.
It runs one target at a time.
Use it on a spare, always-on Linux host, because a long run is too slow for CI.

```sh
scripts/fuzz-long.sh --fuzztime 10s --only 'kit .*FuzzDecodeJSON'
```

The nightly workflow fuzzes only two targets of the kit for 60 seconds each.
A long run reaches deeper inputs and finds bugs that a short run misses.
It is not part of `make` or CI.

## What the script does

1. It finds each `func Fuzz...` in the root module, `kit/`, and `plugin-sdk/`.
2. For each target, it runs `go test -run '^$' -fuzz '^<name>$' -fuzztime <time> -parallel <n>`.
3. It writes one log file for each target.
4. It compares the files under `testdata/fuzz/` before and after each target.
5. If a new file appears, it prints the path, runs the optional notify command, and continues with the next target.
6. At the end, it exits with code 1 when any target failed.

Run `scripts/fuzz-long.sh --list` to see the targets.

The script takes the lock directory `lock` in the log directory, so two runs never overlap.
If a run is killed, remove that directory.

## Options

| Option | Env variable | Default | What it does |
| --- | --- | --- | --- |
| `--fuzztime` | `FUZZ_TIME` | `2h` | The time for each target. Use a Go duration such as `30m` or `10s`. |
| `--parallel` | `FUZZ_PARALLEL` | `2` | The number of fuzz workers for each target. |
| `--only` | `FUZZ_ONLY` | all targets | An extended regular expression. It matches the line `<module> <package> <name>` of `--list`. |
| none | `FUZZ_CACHE_MAX_MB` | `2048` | The size limit of the Go fuzz cache. |
| none | `FUZZ_LOG_DIR` | `$XDG_STATE_HOME/spinup-fuzz` | The directory for the logs and the lock. Without `XDG_STATE_HOME`, it is `~/.local/state/spinup-fuzz`. |
| none | `FUZZ_NOTIFY_CMD` | empty | A command that `bash -c` runs when a target fails. |

The total time is the number of targets times `--fuzztime`.
With the default of `2h` and six targets, a run takes about 12 hours.
For a nightly timer, use `1h` or less.

## The fuzz cache

Go keeps the interesting inputs of each fuzz run in its fuzz cache, under the Go build cache.
The cache grows with each run.
Before each target, the script measures the cache.
If the cache is larger than `FUZZ_CACHE_MAX_MB`, the script runs `go clean -fuzzcache`.
The next run then starts from the committed seed corpus.

## A new crasher

When a fuzz target finds a failing input, Go writes it to `testdata/fuzz/<FuzzName>/<hash>` in the package directory.
The script prints the full path, for example:

```text
fuzz-long: NEW CRASHER for kit/httpx FuzzDecodeJSON:
  /home/you/spinup/kit/httpx/testdata/fuzz/FuzzDecodeJSON/5c54fc43aa5f8ca6
```

To handle a crasher:

1. Read the log of the target in the log directory.
2. Reproduce the failure with `go test -run 'FuzzDecodeJSON/5c54fc43aa5f8ca6' ./httpx/`.
3. Fix the bug.
4. Commit the crasher file with the fix. It becomes a regression seed that the normal tests run.

Until you commit or remove the file, the target fails at once on the next run.
The script then exits with code 1 and says that it wrote no new crasher.

## Notify command

If you set `FUZZ_NOTIFY_CMD`, the script runs it for each failed target.
The command reads these variables:

| Variable | Value |
| --- | --- |
| `FUZZ_TARGET` | The module, package, and name of the target. |
| `FUZZ_CRASHERS` | The new crasher files, one for each line. It is empty when no new file appeared. |
| `FUZZ_MESSAGE` | A short message for a person. |

If the command fails, the script ignores the failure.
Keep the command free of secrets in the unit file. Put a token in the env file with mode `0600`.

## Run on a spare host with systemd

The folder `contrib/systemd/` has an example user service and an example nightly timer.
A user unit needs no root access, except for the `loginctl` step.

1. Install Go 1.27.2 or later and git. The script sets `GOTOOLCHAIN=local`.
2. Clone the repository to `~/spinup`.
3. Copy the units and the env file:

   ```sh
   mkdir -p ~/.config/systemd/user
   cp ~/spinup/contrib/systemd/spinup-fuzz.service ~/spinup/contrib/systemd/spinup-fuzz.timer ~/.config/systemd/user/
   cp ~/spinup/contrib/systemd/spinup-fuzz.env.example ~/.config/spinup-fuzz.env
   chmod 600 ~/.config/spinup-fuzz.env
   ```

4. Edit `~/.config/spinup-fuzz.env`. Set the time and the workers.
5. Edit the `Environment=PATH=` line of the service when Go is not in `/usr/local/go/bin`.
6. Keep your user services running after you log out:

   ```sh
   sudo loginctl enable-linger "$USER"
   ```

7. Start the timer:

   ```sh
   systemctl --user daemon-reload
   systemctl --user enable --now spinup-fuzz.timer
   ```

8. Check the timer, and run one short job to test the setup:

   ```sh
   systemctl --user list-timers spinup-fuzz.timer
   FUZZ_TIME=10s ~/spinup/scripts/fuzz-long.sh --only 'kit .*FuzzDecodeJSON'
   ```

To read the output of a run, use `journalctl --user -u spinup-fuzz.service`.
To stop a run, use `systemctl --user stop spinup-fuzz.service`.

A script that runs for hours loads the host.
The unit uses a low CPU priority and idle disk priority.
If a run is active, systemd does not start a second run.

Before each night, update the clone so the run tests current code:

```sh
git -C ~/spinup pull --ff-only
```

You can add this line to the service as `ExecStartPre=/usr/bin/git -C %h/spinup pull --ff-only`.

## Remove the setup

```sh
systemctl --user disable --now spinup-fuzz.timer
rm ~/.config/systemd/user/spinup-fuzz.service ~/.config/systemd/user/spinup-fuzz.timer ~/.config/spinup-fuzz.env
systemctl --user daemon-reload
go clean -fuzzcache
```

## See also

- [CI workflows and their cost](ci.md)
- [Performance loop](performance.md)
