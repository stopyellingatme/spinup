#!/usr/bin/env bash
# Measures a generated spinup app on one and on two CPU cores (issue 84).
# usage: cores.sh prep|calib|setup|run [repeats]|clean
#
# Needs Docker, the image postgres:18.6-trixie, and a built CLI (SPINUP_BIN, default bin/spinup).
# Work files go to CORES_WORK (default: a directory below TMPDIR).
#
# The app, PostgreSQL, and the load generator run in three containers on one Docker network.
# --cpuset-cpus gives each role its own vCPUs of the Docker VM. No port is published during a
# measured run. Results go to results.jsonl, one JSON line for each load run.
set -uo pipefail
H=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$H/../../.." && pwd)
P=${CORES_WORK:-${TMPDIR:-/tmp}/spinup-cores}
SPINUP_BIN=${SPINUP_BIN:-$REPO/bin/spinup}
mkdir -p "$P"
NET=spinup-bench; PG=spinup-bench-pg; APP=spinup-bench-app; IMG=spinup-bench:local
PG_IMG=postgres:18.6-trixie
read -r -a APP_CPUS <<< "${APP_CPUS:-2 3}"; PG_SET=${PG_SET:-4-6}; LG_SET=${LG_SET:-7-9}; SYS_SET=${SYS_SET:-0,1}
OUT=${OUT:-$P/results.jsonl}; WARMUP=${WARMUP:-5s}; DUR=${DUR:-20s}; CONNS=${CONNS:-64}
DB_URL="postgres://postgres:postgres@$PG:5432/app?sslmode=disable"
EMAIL=perf@example.com; PASSWORD='correct horse battery staple'
export PATH=$HOME/.spinup-ci/bin:$PATH

log() { echo "[$(date +%H:%M:%S)] $*"; }
die() { echo "FAILED: $*" >&2; exit 1; }
gone() { docker rm -f "$@" > /dev/null 2>&1; return 0; }

prep() {
  mkdir -p "$P/gen" "$P/img"
  [[ -x $SPINUP_BIN ]] || die "no CLI at $SPINUP_BIN. Try: go build -o bin/spinup ./cmd/spinup"
  [[ -d $P/gen/app ]] && die "$P/gen/app exists. Run: cores.sh clean"
  local env=(env -u DATABASE_URL -u DATABASE_URL_FILE -u GOWORK -u SPINUP_TEMPLATES_DIR -u OTEL_EXPORTER_OTLP_ENDPOINT
    SPINUP_KIT_REPLACE="$REPO/kit" GOTOOLCHAIN=local GOFLAGS=-p=2 GOPROXY=off)
  (cd "$P/gen" && "${env[@]}" nice -n 19 "$SPINUP_BIN" new app --module example.com/app --modules ci,auth,jobs,mail --non-interactive --no-git) > "$P/prep.log" 2>&1 || die "spinup new (see prep.log)"
  python3 -I "$H/envfiles.py" hide "$P/gen/app"
  while IFS= read -r line; do
    [[ -z $line || $line == \#* ]] && continue
    # shellcheck disable=SC2086
    (cd "$P/gen/app" && "${env[@]}" nice -n 19 "$SPINUP_BIN" g resource $line --api-only --non-interactive) >> "$P/prep.log" 2>&1 || die "g resource $line (see prep.log)"
  done < "$REPO/scripts/perf/resources.txt"
  python3 -I "$H/envfiles.py" restore "$P/gen/app"
  (cd "$P/gen/app/api" && "${env[@]}" CGO_ENABLED=0 GOOS=linux GOARCH=arm64 nice -n 19 go build -trimpath -ldflags "-s -w" -o "$P/img/api" ./cmd/api) >> "$P/prep.log" 2>&1 || die "build of the app (see prep.log)"
  (cd "$REPO" && GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH=arm64 nice -n 19 go build -trimpath -o "$P/img/loadgen" ./scripts/perf/loadgen) >> "$P/prep.log" 2>&1 || die "build of loadgen"
  (cd "$REPO" && GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o "$P/img/spin" ./scripts/perf/cores/spin) >> "$P/prep.log" 2>&1 || die "build of spin"
  printf 'FROM scratch\nCOPY api loadgen spin /\n' > "$P/img/Dockerfile"
  docker build -q -t "$IMG" "$P/img" >> "$P/prep.log" 2>&1 || die "docker build"
  log "image $(docker image inspect "$IMG" --format '{{.Architecture}} {{.Size}} bytes'), app binary $(file -b "$P/img/api" | cut -c1-60)"
}

calib() {
  local rounds=${1:-3}
  for r in $(seq 1 "$rounds"); do
    for cpu in 0 1 2 3 4 5 6 7 8 9; do
      echo "{\"round\":$r,\"vcpu\":$cpu,\"ms\":$(docker run --rm --cpuset-cpus="$cpu" "$IMG" /spin)}"
    done
  done | tee "$P/calib.jsonl" | python3 -I "$H/report.py" calib
}

setup() {
  docker network inspect "$NET" > /dev/null 2>&1 || docker network create "$NET" > /dev/null || die "network"
  gone "$PG" "$APP"
  docker run -d --name "$PG" --network "$NET" --cpuset-cpus="$PG_SET" --memory=2g -e POSTGRES_PASSWORD=postgres "$PG_IMG" > /dev/null || die "start of PostgreSQL"
  for _ in $(seq 1 60); do docker exec "$PG" psql -U postgres -qtc 'select 1' > /dev/null 2>&1 && break; sleep 1; done
  sleep 2
  docker exec "$PG" psql -U postgres -qc 'create database app' || die "create database"
  docker run --rm --network "$NET" -e DATABASE_URL="$DB_URL" -e SPINUP_ENV=production -e LOG_LEVEL=warn "$IMG" /api migrate up > "$P/migrate.log" 2>&1 || die "migrate (see migrate.log)"
  # One app with a published port, only to register the perf user.
  docker run -d --name "$APP" --network "$NET" -p 127.0.0.1:18595:8080 -e DATABASE_URL="$DB_URL" -e SPINUP_ENV=production -e LOG_LEVEL=warn "$IMG" /api > /dev/null || die "start of the setup app"
  for _ in $(seq 1 60); do curl -fs -o /dev/null --max-time 2 http://127.0.0.1:18595/healthz && break; sleep 0.5; done
  local body
  body=$(curl -s -D "$P/register.headers" -H 'Content-Type: application/json' -d "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" http://127.0.0.1:18595/api/auth/register)
  local cookie uid
  cookie=$(grep -i '^set-cookie:' "$P/register.headers" | head -1 | sed -E 's/^[^:]+: *//; s/;.*//' | tr -d '\r')
  uid=$(printf '%s' "$body" | python3 -c 'import json,sys; print(json.load(sys.stdin)["user"]["id"])' 2> /dev/null)
  [[ -n $cookie && -n $uid ]] || { docker logs "$APP" 2>&1 | tail -5; die "register: no cookie or no user id: ${body:0:200}"; }
  printf '%s' "$cookie" > "$P/cookie.txt"
  docker exec "$PG" psql -U postgres -d app -qc "INSERT INTO notes (user_id, title, body) SELECT $uid, 'note ' || g, repeat('x', 200) FROM generate_series(1, 100) g" || die "seed"
  local code
  code=$(curl -s -o "$P/list.json" -w '%{http_code}' -H "Cookie: $cookie" 'http://127.0.0.1:18595/api/notes?limit=50')
  gone "$APP"
  log "setup done: user $uid, list answered $code with $(python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1]))["items"]))' "$P/list.json" 2> /dev/null) items, $(wc -c < "$P/list.json" | tr -d ' ') bytes"
}

# stat <file> <container id>...: prints the cgroup file of each container on one line each.
stat() {
  local file=$1; shift
  local paths=()
  for id in "$@"; do paths+=("/hcg/docker/$id/$file"); done
  docker run --rm --cgroupns=host --cpuset-cpus="$SYS_SET" -v /sys/fs/cgroup:/hcg:ro --entrypoint sh "$PG_IMG" -c "for f in ${paths[*]}; do grep -m1 -E '^(usage_usec )?[0-9]' \$f | tr -dc '0-9\n'; done"
}

lg() { docker run --rm --network "$NET" --cpuset-cpus="$LG_SET" --memory=1g "$IMG" /loadgen "$@"; }

one() { # one <cores> <repeat>
  local cores=$1 rep=$2 set
  if [[ $cores == 1 ]]; then set=${APP_CPUS[$((rep % 2))]}; else set="${APP_CPUS[0]},${APP_CPUS[1]}"; fi
  gone "$APP"
  docker run -d --name "$APP" --network "$NET" --cpuset-cpus="$set" --memory=2g --memory-swap=2g -e GOMAXPROCS="$cores" \
    -e DATABASE_URL="$DB_URL" -e SPINUP_ENV=production -e LOG_LEVEL=warn "$IMG" /api > /dev/null || die "start of the app"
  local ok=0
  for _ in $(seq 1 40); do lg -url "http://$APP:8080/healthz" -c 1 -d 200ms -warmup 0s > /dev/null 2>&1 && { ok=1; break; }; sleep 0.3; done
  [[ $ok == 1 ]] || { docker logs "$APP" 2>&1 | tail -5; die "the app did not answer"; }
  local appid pgid; appid=$(docker inspect -f '{{.Id}}' "$APP"); pgid=$(docker inspect -f '{{.Id}}' "$PG")
  local cookie; cookie=$(cat "$P/cookie.txt")
  for wl in healthz list; do
    local url="http://$APP:8080/healthz" args=()
    [[ $wl == list ]] && { url="http://$APP:8080/api/notes?limit=50"; args=(-cookie "$cookie"); }
    local c0 c1 out load
    load=$(sysctl -n vm.loadavg | tr -d '{}' | awk '{print $1}')
    c0=$(stat cpu.stat "$appid" "$pgid" | tr '\n' ' ')
    out=$(lg -url "$url" -c "$CONNS" -warmup "$WARMUP" -d "$DUR" "${args[@]}" 2> /dev/null)
    c1=$(stat cpu.stat "$appid" "$pgid" | tr '\n' ' ')
    [[ -n $out ]] || die "loadgen printed nothing ($wl, $cores cores)"
    python3 -I "$H/report.py" line "$cores" "$wl" "$rep" "$set" "$load" "$c0" "$c1" "$out" | tee -a "$OUT" | python3 -I "$H/report.py" brief
  done
  echo "{\"kind\":\"memory\",\"cores\":$cores,\"repeat\":$rep,\"peak\":$(stat memory.peak "$appid"),\"current\":$(stat memory.current "$appid")}" >> "$OUT"
  gone "$APP"
}

run() {
  local repeats=${1:-5}
  [[ -f $P/cookie.txt ]] || die "no cookie. Run: cores.sh setup"
  log "layout: app vCPUs ${APP_CPUS[*]}, PostgreSQL $PG_SET, load generator $LG_SET, system $SYS_SET. $CONNS connections, warm-up $WARMUP, window $DUR"
  for rep in $(seq 1 "$repeats"); do
    if (( rep % 2 )); then one 1 "$rep"; one 2 "$rep"; else one 2 "$rep"; one 1 "$rep"; fi
  done
  python3 -I "$H/report.py" table "$OUT"
}

clean() {
  gone "$APP" "$PG"
  docker network rm "$NET" > /dev/null 2>&1
  docker image rm "$IMG" > /dev/null 2>&1
  python3 -I "$H/envfiles.py" drop "$P" "$P/gen" "$P/img/api" "$P/img/loadgen" "$P/img/spin"
  log "clean done"
}

case "${1:-}" in
  prep) prep ;;
  calib) shift; calib "$@" ;;
  setup) setup ;;
  run) shift; run "$@" ;;
  clean) clean ;;
  *) echo "usage: cores.sh prep|calib|setup|run [repeats]|clean"; exit 2 ;;
esac
