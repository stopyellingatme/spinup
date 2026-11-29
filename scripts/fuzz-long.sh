#!/usr/bin/env bash
# Run every Go fuzz target for a long time, one target at a time (docs/contributing/fuzz-long.md).
#
# It is not part of make or CI. The nightly workflow fuzzes two targets for 60 seconds each.
# Run this script on a spare, always-on Linux host to fuzz every target for hours.
#
# Usage:  scripts/fuzz-long.sh [--list] [--fuzztime 2h] [--parallel 2] [--only REGEXP]
#   --list        print the targets (module, package, name) and exit
#   --fuzztime    the time for each target (default 2h, a Go duration such as 30m or 10s)
#   --parallel    the number of fuzz workers for each target (default 2)
#   --only        run only the targets whose "module package name" line matches the extended REGEXP
#
# Env:    FUZZ_TIME             same as --fuzztime
#         FUZZ_PARALLEL         same as --parallel
#         FUZZ_ONLY             same as --only
#         FUZZ_CACHE_MAX_MB     the size limit of the Go fuzz cache (default 2048). Before each target,
#                               the script runs `go clean -fuzzcache` when the cache is larger.
#         FUZZ_LOG_DIR          the directory for one log file per target
#                               (default ${XDG_STATE_HOME:-$HOME/.local/state}/spinup-fuzz)
#         FUZZ_NOTIFY_CMD       an optional command (run with bash -c) when a target fails. The script
#                               exports FUZZ_TARGET, FUZZ_CRASHERS (new files, one for each line),
#                               and FUZZ_MESSAGE. A failure of the command is ignored.
#
# Exit:   0 when no target failed. 1 when a target failed or a new crasher appeared under
#         testdata/fuzz. 2 for a usage or pre-flight error (the notify command also runs
#         for a pre-flight error, with the target "preflight"). The script prints the path of each new crasher.
set -euo pipefail

export GOTOOLCHAIN=local

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
fuzztime=${FUZZ_TIME:-2h}
parallel=${FUZZ_PARALLEL:-2}
only=${FUZZ_ONLY:-}
cache_max_mb=${FUZZ_CACHE_MAX_MB:-2048}
log_dir=${FUZZ_LOG_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/spinup-fuzz}
list_only=0

die() { echo "fuzz-long: $1" >&2; echo "Try: $2" >&2; exit 2; }

while [[ $# -gt 0 ]]; do
  case $1 in
    --list) list_only=1; shift ;;
    --fuzztime) [[ $# -ge 2 ]] || die "--fuzztime needs a value" "--fuzztime 2h"; fuzztime=$2; shift 2 ;;
    --parallel) [[ $# -ge 2 ]] || die "--parallel needs a value" "--parallel 2"; parallel=$2; shift 2 ;;
    --only) [[ $# -ge 2 ]] || die "--only needs a value" "--only 'kit .*FuzzDecodeJSON'"; only=$2; shift 2 ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d;s/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown argument: $1" "scripts/fuzz-long.sh --help" ;;
  esac
done

[[ $parallel =~ ^[1-9][0-9]*$ ]] || die "--parallel is not a positive number: $parallel" "--parallel 2"
[[ $cache_max_mb =~ ^[1-9][0-9]*$ ]] || die "FUZZ_CACHE_MAX_MB is not a positive number: $cache_max_mb" "FUZZ_CACHE_MAX_MB=2048"
[[ $fuzztime =~ ^([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h))+$ ]] || die "--fuzztime is not a Go duration: $fuzztime" "--fuzztime 2h"

# targets prints one line for each fuzz target: "<module dir> <package dir> <name>".
# The directories are relative to the repository root. The root module uses ".".
# The root module search skips kit and plugin-sdk, because each has its own module.
targets() {
  local module file path name
  for module in . kit plugin-sdk; do
    [[ -d $root/$module ]] || continue
    (cd "$root/$module" && grep -rE --include='*_test.go' --exclude-dir=kit --exclude-dir=plugin-sdk \
      --exclude-dir=testdata --exclude-dir=node_modules '^func Fuzz[A-Za-z0-9_]*\(' . || true) |
      while IFS= read -r file; do
        path=${file%%:*}
        name=${file#*:func }
        name=${name%%(*}
        echo "$module $(dirname "${path#./}") $name"
      done
  done | sort
}

selected() {
  if [[ -n $only ]]; then targets | grep -E -- "$only" || true; else targets; fi
}

if [[ $list_only -eq 1 ]]; then targets; exit 0; fi

notify() { # target, crasher lines
  local message="fuzz-long: $1 failed"
  if [[ -n $2 ]]; then message="$message. New crasher: $(tr '\n' ' ' <<<"$2")"; fi
  [[ -n ${FUZZ_NOTIFY_CMD:-} ]] || return 0
  FUZZ_TARGET=$1 FUZZ_CRASHERS=$2 FUZZ_MESSAGE=$message bash -c "$FUZZ_NOTIFY_CMD" ||
    echo "fuzz-long: the notify command failed (ignored)" >&2
}

# preflight_die reports a failure before any target runs. It also runs the notify command,
# so an unattended host does not fail in silence.
preflight_die() {
  echo "fuzz-long: $1" >&2
  echo "Try: $2" >&2
  notify "preflight" "" || true
  exit 2
}

command -v go >/dev/null 2>&1 || preflight_die "go is not on PATH" "install Go, or add its bin directory to PATH"

list=$(selected)
[[ -n $list ]] || preflight_die "no fuzz target matches: ${only:-<all>}" "scripts/fuzz-long.sh --list"

mkdir -p "$log_dir"
lock="$log_dir/lock"
if command -v flock >/dev/null 2>&1; then
  # The kernel releases this lock when the process ends, so a crash or a power loss leaves no stale lock.
  exec 9>"$log_dir/lock.flock"
  flock -n 9 || preflight_die "another run holds the lock $log_dir/lock.flock" "wait for the other run to end"
else
  # Fallback without flock (macOS). The lock directory holds the PID. A dead PID makes the lock stale.
  if ! mkdir "$lock" 2>/dev/null; then
    if kill -0 "$(cat "$lock/pid" 2>/dev/null || echo 0)" 2>/dev/null; then
      preflight_die "another run holds the lock $lock" "wait for it to end"
    fi
    echo "fuzz-long: removing the stale lock $lock" >&2
    rm -rf "$lock"
    mkdir "$lock" 2>/dev/null || preflight_die "cannot take the lock $lock" "remove the directory if no run is active"
  fi
  echo $$ >"$lock/pid"
  trap 'rm -rf "$lock"' EXIT
fi

# trim_cache keeps the Go fuzz cache under the limit. A clean run costs only the cached corpus.
trim_cache() {
  local cache kb
  cache=$(go env GOCACHE)/fuzz
  [[ -d $cache ]] || return 0
  kb=$(du -sk "$cache" | awk '{print $1}')
  if (( kb / 1024 > cache_max_mb )); then
    echo "fuzz-long: the fuzz cache is $((kb / 1024)) MB, over the limit of $cache_max_mb MB. Running go clean -fuzzcache."
    go clean -fuzzcache
  fi
}

# crasher_files prints each file under every testdata/fuzz directory of the repository.
crasher_files() {
  (cd "$root" && find . \( -name node_modules -o -name .git \) -prune -o -path '*/testdata/fuzz/*' -type f -not -path './docs/*' -print | sort)
}

failed=0
count=0
while read -r module dir name; do
  count=$((count + 1))
  if [[ $module == . ]]; then label="$dir $name"; else label="$module/$dir $name"; fi
  log="$log_dir/$(echo "$label" | tr '/ ' '--').log"
  echo "fuzz-long: [$(date '+%F %T')] start $label for $fuzztime with $parallel workers"
  trim_cache
  before=$(mktemp)
  crasher_files >"$before"
  set +e
  (cd "$root/$module" && go test -run '^$' -fuzz "^${name}\$" -fuzztime "$fuzztime" \
    -parallel "$parallel" -timeout 0 "./$dir") 2>&1 | tee "$log" | tail -n 8
  rc=${PIPESTATUS[0]}
  set -e
  new=$(crasher_files | comm -13 "$before" - || true)
  rm -f "$before"
  if [[ -n $new ]]; then
    failed=1
    echo "fuzz-long: NEW CRASHER for $label:" >&2
    while IFS= read -r f; do echo "  $root/${f#./}" >&2; done <<<"$new"
    notify "$label" "$new"
  elif [[ $rc -ne 0 ]]; then
    failed=1
    echo "fuzz-long: $label failed with exit code $rc and wrote no new crasher. Try: read $log" >&2
    notify "$label" ""
  fi
  echo "fuzz-long: [$(date '+%F %T')] end $label (exit $rc, log $log)"
done <<<"$list"

if [[ $failed -ne 0 ]]; then
  echo "fuzz-long: at least one target failed. Try: fix the bug, then move the crasher file to a regression test" >&2
  exit 1
fi
echo "fuzz-long: $count targets ran with no failure"
