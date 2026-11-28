#!/usr/bin/env bash
# Builds a static linux/arm64 loadgen binary.
#
# Usage: scripts/perf/loadgen/build-linux.sh <output path>
# Example: scripts/perf/loadgen/build-linux.sh /tmp/loadgen-linux-arm64
#
# The binary has no C library and no build path (CGO_ENABLED=0, -trimpath). A container with
# a Linux arm64 kernel can run it, for example on the Docker VM of an Apple silicon machine.
set -euo pipefail

if [[ $# -ne 1 || -z "${1:-}" ]]; then
  echo "build-linux.sh: the output path is missing" >&2
  echo "Try: scripts/perf/loadgen/build-linux.sh /tmp/loadgen-linux-arm64" >&2
  exit 2
fi
out="$1"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"

mkdir -p "$(dirname "$out")"
cd "$root"
if ! GOTOOLCHAIN="${GOTOOLCHAIN:-local}" GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -trimpath -ldflags "-s -w" -o "$out" ./scripts/perf/loadgen; then
  echo "build-linux.sh: the build of ./scripts/perf/loadgen failed" >&2
  echo "Try: run 'go build ./scripts/perf/loadgen' in $root and fix the error" >&2
  exit 1
fi
echo "built $out"
