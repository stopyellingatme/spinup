# shellcheck shell=bash
# The no-node environment of the e2e launcher (ADR 0039 sections 12.11.1 and 12.11.4).
# run.sh sources this file before the CLI build. It is the shell form of NoNodeEnv in
# internal/testutil/nonode.go, without the proxy block: the launcher can need the network
# (E2E_ONLINE, E2E_INSTALL_BROWSER).
#
#   nonode_enter <dir>  finds a bun at or above the floor, builds <dir>/bin with a spy for each
#                       blocked name and links to bun and bunx, replaces each PATH directory that
#                       holds a blocked name with a shadow directory, and puts <dir>/bin first on PATH.
#   nonode_check        fails with the text of the spy log when a spy was called.
#
# After nonode_enter, NONODE_BUN is the chosen bun and NONODE_LOG is the path of the spy log.

nonode_blocked=(node nodejs npm npx corepack pnpm pnpx yarn yarnpkg)
NONODE_BUN=""
NONODE_LOG=""

# nonode_floor prints the bun floor: the npm.bun pin of internal/stackversions/stackversions.yaml.
nonode_floor() {
  local repo stack floor
  repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
  stack="$repo/internal/stackversions/stackversions.yaml"
  floor="$(awk '/^[^ #]/ { section = $1 } section == "npm:" && $1 == "bun:" { print $2; exit }' "$stack" 2>/dev/null)"
  if [[ -z "$floor" ]]; then
    echo "nonode: the bun floor is missing: $stack has no npm.bun pin." >&2
    echo "  Try: restore internal/stackversions/stackversions.yaml from git" >&2
    return 1
  fi
  printf '%s\n' "$floor"
}

# nonode_version_ok <version> <floor> is true when the major, minor, and patch numbers of version
# are at or above those of floor. A text that is not a version is below every floor.
nonode_version_ok() {
  local version="${1#v}" floor="${2#v}"
  version="${version%%[-+]*}"
  floor="${floor%%[-+]*}"
  local -a v f
  IFS=. read -r -a v <<<"$version"
  IFS=. read -r -a f <<<"$floor"
  [[ ${#v[@]} -eq 3 && ${#f[@]} -eq 3 ]] || return 1
  local index
  for index in 0 1 2; do
    [[ "${v[index]}" =~ ^[0-9]+$ && "${f[index]}" =~ ^[0-9]+$ ]] || return 1
    if ((10#${v[index]} > 10#${f[index]})); then return 0; fi
    if ((10#${v[index]} < 10#${f[index]})); then return 1; fi
  done
  return 0
}

# nonode_find_bun prints the first bun at or above the floor. The order is the env SPINUP_BUN (a
# file, or a directory that holds bun), then each bun on PATH, then $HOME/.spinup-ci/bin/bun.
# A bun below the floor is skipped, as FindBun in internal/testutil/bun.go does.
nonode_find_bun() {
  local floor
  floor="$(nonode_floor)" || return 1
  local -a candidates=()
  if [[ -n "${SPINUP_BUN:-}" ]]; then
    if [[ -d "$SPINUP_BUN" ]]; then
      candidates+=("$SPINUP_BUN/bun")
    else
      candidates+=("$SPINUP_BUN")
    fi
  fi
  local dir
  local -a dirs
  IFS=: read -r -a dirs <<<"$PATH"
  for dir in ${dirs[@]+"${dirs[@]}"}; do
    [[ -n "$dir" ]] && candidates+=("$dir/bun")
  done
  candidates+=("$HOME/.spinup-ci/bin/bun")

  local candidate version rejected=""
  for candidate in "${candidates[@]}"; do
    [[ -f "$candidate" && -x "$candidate" ]] || continue
    version="$("$candidate" --version 2>/dev/null)" || version=""
    if nonode_version_ok "$version" "$floor"; then
      case "$candidate" in
        /*) printf '%s\n' "$candidate" ;;
        *) printf '%s/%s\n' "$(cd "$(dirname "$candidate")" && pwd)" "$(basename "$candidate")" ;;
      esac
      return 0
    fi
    rejected+="    $candidate (version ${version:-unknown})"$'\n'
  done
  if [[ -n "$rejected" ]]; then
    echo "nonode: no bun at or above the floor $floor was found. These bun binaries are too old:" >&2
    printf '%s' "$rejected" >&2
  else
    echo "nonode: bun is missing: no bun was found in SPINUP_BUN, on PATH, or in \$HOME/.spinup-ci/bin." >&2
  fi
  echo "  Try: run scripts/ci/install-tools.sh bun, or set SPINUP_BUN to a bun $floor or newer" >&2
  return 1
}

# nonode_has_blocked <dir> is true when dir holds an entry with a blocked name.
nonode_has_blocked() {
  local name
  for name in "${nonode_blocked[@]}"; do
    if [[ -e "$1/$name" || -L "$1/$name" ]]; then return 0; fi
  done
  return 1
}

nonode_is_blocked() {
  local name
  for name in "${nonode_blocked[@]}"; do
    [[ "$1" == "$name" ]] && return 0
  done
  return 1
}

# nonode_shadow <dir> <shadow> prints dir when it holds no blocked name. Otherwise it fills shadow
# with a link to every other executable of dir and prints shadow.
nonode_shadow() {
  local dir=$1 shadow=$2
  if [[ -z "$dir" || ! -d "$dir" ]] || ! nonode_has_blocked "$dir"; then
    printf '%s\n' "$dir"
    return 0
  fi
  mkdir -p "$shadow" || {
    echo "nonode: the shadow directory $shadow of $dir cannot be created." >&2
    echo "  Try: check the permissions of $(dirname "$shadow")" >&2
    return 1
  }
  local source name
  while IFS= read -r -d '' source; do
    name="${source##*/}"
    nonode_is_blocked "$name" && continue
    [[ -f "$source" && -x "$source" ]] || continue
    ln -s "$source" "$shadow/$name" || {
      echo "nonode: the link of $source into $shadow failed." >&2
      echo "  Try: check symlink support in $shadow" >&2
      return 1
    }
  done < <(find "$dir" -mindepth 1 -maxdepth 1 -print0 2>/dev/null)
  printf '%s\n' "$shadow"
}

# nonode_enter <dir> builds the no-node environment in dir (a new or empty directory) and
# changes PATH of the current shell. Every PATH directory that holds no blocked name stays as it is.
nonode_enter() {
  local dir=${1:?nonode_enter needs a directory}
  local bun
  bun="$(nonode_find_bun)" || return 1
  mkdir -p "$dir/bin" || {
    echo "nonode: the directory $dir/bin cannot be created." >&2
    echo "  Try: check the permissions of $dir" >&2
    return 1
  }
  dir="$(cd "$dir" && pwd)"
  local log="$dir/spy.log"
  : >"$log"
  # The spy is a shell script, not Node. It records the call and fails like a missing command.
  local spy name quoted
  quoted="'${log//\'/\'\"\'\"\'}'"
  spy="#!/bin/sh
printf '%s\\n' \"\$0 \$*\" >> $quoted
exit 127
"
  for name in "${nonode_blocked[@]}"; do
    if ! { printf '%s' "$spy" >"$dir/bin/$name" && chmod 755 "$dir/bin/$name"; }; then
      echo "nonode: the spy $dir/bin/$name cannot be written." >&2
      echo "  Try: check the permissions of $dir/bin" >&2
      return 1
    fi
  done
  for name in bun bunx; do
    if ! ln -sf "$bun" "$dir/bin/$name"; then
      echo "nonode: the link $dir/bin/$name to $bun failed." >&2
      echo "  Try: check symlink support in $dir/bin" >&2
      return 1
    fi
  done

  local -a dirs parts=("$dir/bin")
  local entry shadow index=0
  IFS=: read -r -a dirs <<<"$PATH"
  for entry in ${dirs[@]+"${dirs[@]}"}; do
    shadow="$(nonode_shadow "$entry" "$dir/shadow-$index")" || return 1
    parts+=("$shadow")
    index=$((index + 1))
  done
  local joined
  joined="$(IFS=:; printf '%s' "${parts[*]}")"
  export PATH="$joined"
  NONODE_BUN="$bun"
  NONODE_LOG="$log"
  export NONODE_BUN NONODE_LOG
  echo "nonode: bun $("$bun" --version) at $bun, spy log $log"
}

# nonode_check fails when the spy log has content. It prints the path of the log in both cases.
nonode_check() {
  if [[ -z "$NONODE_LOG" ]]; then
    echo "nonode: the check has no spy log, because nonode_enter did not run." >&2
    echo "  Try: call nonode_enter <dir> before the commands" >&2
    return 1
  fi
  if [[ ! -f "$NONODE_LOG" ]]; then
    echo "nonode: the spy log $NONODE_LOG is missing." >&2
    echo "  Try: keep the directory of nonode_enter until nonode_check runs" >&2
    return 1
  fi
  if [[ -s "$NONODE_LOG" ]]; then
    echo "nonode: the run called a blocked tool. The spy log $NONODE_LOG holds:" >&2
    cat "$NONODE_LOG" >&2
    echo "  Try: run each JavaScript tool as bun --bun or bunx --bun" >&2
    return 1
  fi
  echo "nonode: no blocked tool was called (the spy log $NONODE_LOG is empty)"
}
