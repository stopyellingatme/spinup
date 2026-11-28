#!/usr/bin/env bash
# Fill the Go module cache and the bun cache for the tests.
# Usage: scripts/ci/warm-cache.sh [go] [bun]    (default: both)
#
# Some tests build or install a generated app with GOPROXY=off or "bun install --offline".
# They need every module and package of the generated app in the local caches first.
# This script downloads them. It never changes files in the repository.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

die() {
  printf 'warm-cache: %s\nTry: %s\n' "$1" "$2" >&2
  exit 1
}

# warm_go_app downloads the modules of one generated app directory (go.mod and tools.mod).
# The kit may be unpublished at the version of the app. So the copy replaces the kit
# with the kit directory of this repository, as the tests do.
warm_go_app() { # directory with go.mod
  local dir=$1 copy
  copy=$(mktemp -d "$work/app.XXXXXX")
  cp "$dir/go.mod" "$copy/go.mod"
  [[ -f $dir/go.sum ]] && cp "$dir/go.sum" "$copy/go.sum"
  [[ -f $dir/tools.mod ]] && cp "$dir/tools.mod" "$copy/tools.mod"
  [[ -f $dir/tools.sum ]] && cp "$dir/tools.sum" "$copy/tools.sum"
  (
    cd "$copy"
    export GOWORK=off GOFLAGS=-mod=mod
    go mod edit -replace "github.com/stopyellingatme/spinup/kit=$root/kit"
    echo "warm-cache: go modules of ${dir#"$root"/}"
    go mod download
    if [[ -f tools.mod ]]; then
      if [[ -f tools.sum ]]; then
        # The tool module has its own sum file. The kit replace is not needed there.
        go mod download -modfile=tools.mod
      fi
    fi
  )
}

warm_go() {
  command -v go >/dev/null 2>&1 || die "go is not on PATH" "set up Go before this step"
  echo "warm-cache: go modules of the repository and the kit"
  (cd "$root" && go mod download)
  (cd "$root/kit" && go mod download)
  # Every generated app: the golden trees and the frozen upgrade corpora.
  # The plugin test project is not a generated app.
  local gomod
  while IFS= read -r gomod; do
    warm_go_app "$(dirname "$gomod")"
  done < <(find "$root/testdata/golden" "$root/testdata/corpus" -name go.mod -not -path '*/node_modules/*' | sort)
}

warm_bun() {
  command -v bun >/dev/null 2>&1 || {
    echo "warm-cache: bun is not on PATH; skip the bun cache"
    return
  }
  local lock copy
  while IFS= read -r lock; do
    copy=$(mktemp -d "$work/bun.XXXXXX")
    cp "$(dirname "$lock")/package.json" "$lock" "$copy/"
    echo "warm-cache: bun cache for ${lock#"$root"/}"
    (cd "$copy" && bun install --frozen-lockfile --ignore-scripts --silent)
  done < <(find "$root/testdata/golden" "$root/internal/gen/service/templates" -name bun.lock -not -path '*/node_modules/*' | sort)
}

targets=("$@")
[[ ${#targets[@]} -gt 0 ]] || targets=(go bun)
for target in "${targets[@]}"; do
  case "$target" in
    go) warm_go ;;
    bun) warm_bun ;;
    *) die "unknown target $target" "pass go, bun, or nothing" ;;
  esac
done
