#!/bin/sh
# Managed by spinup. The VM does not need the spinup binary.
set -eu
export LC_ALL=C
app='todo'
base="/opt/$app/backups"
metrics="$base/metrics/backup.prom"
retention=''
max_age_seconds='0'
backend=pgbackrest
if [ -f "$base/backend" ]; then backend=$(cat "$base/backend"); fi
case "$backend" in pgbackrest|pgdump|walg) ;; *) echo 'Unknown backup backend' >&2; exit 1 ;; esac
if [ -z "$retention" ]; then
    if [ "$backend" = pgdump ]; then retention=7; else retention=4; fi
fi
kind=${1-}
case "$kind" in full|diff|verify|prune) ;; *) printf '%s\n' 'Backup operation failed because the operation is invalid' 'Try: run run.sh full|diff|verify|prune' >&2; exit 1 ;; esac
umask 077
mkdir -p "$base"
# Serialize scheduled backups, verification, and retention for this app.
exec 9>"$base/run.lock"
flock 9
# The current release contains the base project's Compose files and environment.
if [ "$kind" != prune ] || [ "$backend" != pgdump ]; then cd "/opt/$app/current"; fi
COMPOSE_FILE=compose.edge.yml
if [ "$backend" = pgbackrest ] && [ -f compose.backups.yml ]; then COMPOSE_FILE="$COMPOSE_FILE:compose.backups.yml"; fi
if [ "$backend" = walg ]; then COMPOSE_FILE="$COMPOSE_FILE:compose.backups-walg.yml"; fi
export COMPOSE_FILE
compose() { docker compose -p "$app" exec -T postgres "$@"; }
pgbackrest() {
    compose sh -c 'for f in /run/secrets/PGBACKREST_*; do [ -f "$f" ] && export "${f##*/}=$(cat "$f")"; done; exec pgbackrest "$@"' pgbackrest "--stanza=$app" "$@"
}

walg() {
    compose sh -c 'set -eu; for f in /run/secrets/WALG_* /run/secrets/AWS_*; do [ -f "$f" ] || continue; value=$(cat "$f"); export "${f##*/}=$value"; done; : "${WALG_S3_PREFIX:?WALG_S3_PREFIX is required}" "${WALG_LIBSODIUM_KEY:?WALG_LIBSODIUM_KEY is required}"; exec wal-g "$@"' wal-g "$@"
}

pgdump_prune() {
    # Bootstrap installs Python. Keep validation and removal under the runner lock.
    python3 - "$base/pgdump" "$retention" "$max_age_seconds" "$started" <<'PGDUMP_PRUNE'
import datetime, os, re, stat, sys

def prune():
    directory, count, age, now = sys.argv[1:]
    if not re.fullmatch(r"[0-9]+", count) or int(count) < 1:
        raise ValueError("retention must be a positive integer")
    if not re.fullmatch(r"[0-9]+", age):
        raise ValueError("maximum age must be integer seconds")
    count, age, now = int(count), int(age), int(now)
    if os.path.realpath(directory) != directory:
        raise ValueError("dump directory resolves to another path")
    if not os.path.lexists(directory):
        return
    fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        dumps = []
        with os.scandir(fd) as entries:
            for entry in entries:
                name = entry.name
                if not name.endswith(".dump"):
                    continue
                if not re.fullmatch(r"[0-9]{8}T[0-9]{6}ZF\.dump", name):
                    raise ValueError("invalid dump label: " + name)
                created = datetime.datetime.strptime(name, "%Y%m%dT%H%M%SZF.dump").replace(tzinfo=datetime.timezone.utc).timestamp()
                info = os.stat(name, dir_fd=fd, follow_symlinks=False)
                if not stat.S_ISREG(info.st_mode):
                    raise ValueError("dump path is not a regular file: " + name)
                dumps.append((name, created, info))
        # Match CLI ordering. Age expiry uses labels, and count alone uses mtime.
        dumps.sort(key=lambda dump: (dump[1] if age else int(dump[2].st_mtime), dump[0]))
        expired = [dump for i, dump in enumerate(dumps)
                   if i < len(dumps) - 1 and (i < len(dumps) - count or (age and dump[1] <= now - age))]
        # Validate every candidate before deleting any file. Do not follow links.
        for name, _, original in expired:
            current = os.stat(name, dir_fd=fd, follow_symlinks=False)
            if not stat.S_ISREG(current.st_mode) or (current.st_dev, current.st_ino) != (original.st_dev, original.st_ino):
                raise ValueError("dump path changed during expiry: " + name)
        for name, _, _ in expired:
            os.unlink(name, dir_fd=fd)
    finally:
        os.close(fd)

try:
    prune()
except (OSError, ValueError) as error:
    print("Prune pgdump backups failed: " + str(error), file=sys.stderr)
    print("Try: inspect the dump directory and the retention settings, then run prune again", file=sys.stderr)
    sys.exit(1)
PGDUMP_PRUNE
}

walg_verify() (
    set -eu
    label=$(walg backup-list --json --detail | python3 -c 'import json,re,sys; b=max(json.load(sys.stdin),key=lambda b:(b.get("finish_time") or b["time"],b["backup_name"])); n=b["backup_name"]; assert re.fullmatch(r"base_[0-9A-F]{24}(_D_[0-9A-F]{24})?",n); print(n)') || exit 1
    id=$(docker compose -p "$app" ps -aq postgres) || exit 1
    # Inspect only non-secret metadata. Never copy the live container environment.
    values=$(docker inspect --format '{{json .}}' "$id" | python3 -c 'import json,sys; p=json.load(sys.stdin); e=dict(v.split("=",1) for v in p["Config"]["Env"]); d=e["PGDATA"]; m=next(m["Destination"] for m in p["Mounts"] if m["Destination"] in ("/var/lib/postgresql","/var/lib/postgresql/data") and d.startswith(m["Destination"]+"/")); v=[p["Image"],p["Config"]["User"],d,m,e["POSTGRES_USER"],e["POSTGRES_DB"]]; assert all(v) and not any(any(c.isspace() for c in s) for s in v); print(" ".join(v))') || exit 1
    set -f
    set -- $values
    [ "$#" -eq 6 ] || exit 1
    image=$1 user=$2 pgdata=$3 mount=$4 dbuser=$5 db=$6
    name="$app-verify-$label"
    owner="scheduled-$$-$started"
    cleanup() {
        owned=$(docker ps -aq --filter "name=^/$name$" --filter "label=spinup.walg.operation=$owner") || return 1
        if [ -n "$owned" ]; then docker rm -fv -- "$owned"; fi
    }
    trap 'cleanup || exit 1' 0
    trap 'exit 1' HUP INT TERM
    recovery=$(cat <<'WALG_RECOVERY'
set -eu; for f in /run/secrets/WALG_* /run/secrets/AWS_*; do [ -f "$f" ] || continue; value=$(cat "$f"); export "${f##*/}=$value"; done; : "${WALG_S3_PREFIX:?WALG_S3_PREFIX is required}" "${WALG_LIBSODIUM_KEY:?WALG_LIBSODIUM_KEY is required}";
wal-g backup-fetch "$PGDATA" "$1"
# Remove settings inherited from a previous recovery.
if [ -f "$PGDATA/postgresql.auto.conf" ]; then
 sed '/^[ 	]*recovery_target/d; /^[ 	]*restore_command[ 	]*=/d' "$PGDATA/postgresql.auto.conf" > "$PGDATA/spinup.auto.conf"
 mv "$PGDATA/spinup.auto.conf" "$PGDATA/postgresql.auto.conf"
fi
printf '%s\n' 'restore_command = '\''wal-g wal-fetch "%f" "%p"'\''' "recovery_target_timeline = 'latest'" "recovery_target_action = 'promote'" >> "$PGDATA/postgresql.auto.conf"
if [ -n "$2" ]; then
 printf "recovery_target_time = '%s'\n" "$2" >> "$PGDATA/postgresql.auto.conf"
else
 printf "recovery_target = 'immediate'\n" >> "$PGDATA/postgresql.auto.conf"
fi
rm -f "$PGDATA/standby.signal"
touch "$PGDATA/recovery.signal"
exec postgres -c archive_mode=off
WALG_RECOVERY
    )
    docker create --name "$name" --pull never --network "$app-backup" \
        --label "spinup.walg.operation=$owner" --env "PGDATA=$pgdata" \
        --mount "type=volume,dst=$mount" \
        --mount "type=bind,src=/opt/$app/secrets,dst=/run/secrets,readonly" \
        --entrypoint sh "$image" -c '
        set -eu
        mkdir -p "$PGDATA"; chmod 0700 "$PGDATA"; chown -R "$1" "$2"; user=$1; shift 2
        exec gosu "$user" sh -c "$@"
        ' walg "$user" "$mount" "$recovery" walg "$label" '' > /dev/null || exit 1
    docker start "$name" > /dev/null || exit 1
    count=$(docker exec --user "$user" "$name" sh -c '
        set -eu; i=0
        until pg_isready -U "$1" -d "$2" >/dev/null 2>&1 && [ "$(psql -U "$1" -d "$2" -XAt -v ON_ERROR_STOP=1 -c "SELECT pg_is_in_recovery()")" = f ]; do
            i=$((i+1)); [ "$i" -lt 120 ] || exit 1; sleep 1
        done
        exec psql -U "$1" -d "$2" -XAt -v ON_ERROR_STOP=1 -c "SELECT count(*) FROM goose_db_version"
        ' walg "$dbuser" "$db") || exit 1
    case "$count" in ''|*[!0-9]*) exit 1 ;; esac
)

# Replace the series in this update. Preserve all other series and metadata.
write_metrics() (
    mkdir -p "$base/metrics" || exit 1
    if ! chmod 0755 "$base/metrics"; then
        # Docker can create a missing bind source as root.
        sudo -n chown --reference="$base" "$base/metrics" || exit 1
        chmod 0755 "$base/metrics" || exit 1
    fi
    exec 8>"$base/metrics/.lock" || exit 1
    flock 8 || exit 1
    tmp=$(mktemp "$metrics.tmp.XXXXXX") || exit 1
    trap 'rm -f "$tmp" "$tmp.old" "$tmp.new"' 0
    trap 'exit 1' HUP INT TERM
    if [ -e "$metrics" ]; then cat "$metrics" > "$tmp.old" || exit 1; else : > "$tmp.old"; fi
    if [ "$kind" = verify ]; then
        awk '$1 != "backup_last_verify_timestamp_seconds" && $1 != "backup_last_verify_ok" && $1 != "backup_last_verify_rto_seconds"' "$tmp.old" > "$tmp.new" || exit 1
        printf 'backup_last_verify_timestamp_seconds %s\nbackup_last_verify_ok %s\nbackup_last_verify_rto_seconds %s\n' "$finished" "$ok" "$elapsed" >> "$tmp.new" || exit 1
    else
        awk -v label="{kind=\"$kind\"}" '$1 != "backup_last_success_timestamp_seconds" label && $1 != "backup_last_size_bytes" label' "$tmp.old" > "$tmp.new" || exit 1
        printf 'backup_last_success_timestamp_seconds{kind="%s"} %s\nbackup_last_size_bytes{kind="%s"} %s\n' "$kind" "$finished" "$kind" "$size" >> "$tmp.new" || exit 1
    fi
    sort "$tmp.new" > "$tmp" || exit 1
    chmod 0644 "$tmp" || exit 1
    mv -f "$tmp" "$metrics" || exit 1
)

started=$(date +%s)
if [ "$kind" = prune ]; then
    case "$backend" in
        pgdump) pgdump_prune ;;
        pgbackrest) pgbackrest "--repo1-retention-full=$retention" expire ;;
        walg) walg delete retain FULL "$retention" --confirm ;;
    esac
    exit 0
fi
ok=1
if [ "$kind" = verify ]; then
    if [ "$backend" = pgbackrest ]; then
        if ! pgbackrest verify; then ok=0; fi
    elif [ "$backend" = walg ]; then
        if ! walg_verify; then ok=0; fi
    else
        newest=
        for dump in "$base"/pgdump/*.dump; do [ ! -f "$dump" ] || newest=$dump; done
        if [ -z "$newest" ]; then
            echo 'No dump exists to verify' >&2
            ok=0
        elif ! compose pg_restore --list < "$newest" > /dev/null; then
            ok=0
        fi
    fi
elif [ "$backend" = pgbackrest ]; then
    pgbackrest stanza-create
    pgbackrest "--type=$kind" backup
    # Bootstrap installs Python. No secret enters these numeric results.
    info=$(pgbackrest --output=json info)
    values=$(printf '%s' "$info" | python3 -c 'import json,sys; b=json.load(sys.stdin)[0]["backup"][-1]; print(b["type"], int(b["info"]["size"]))')
    set -- $values
    kind=$1
    size=$2
    case "$kind" in full|diff|incr) ;; *) echo 'Invalid backup kind' >&2; exit 1 ;; esac
elif [ "$backend" = walg ]; then
    compose sh -c 'set -eu; for f in /run/secrets/WALG_* /run/secrets/AWS_*; do [ -f "$f" ] || continue; value=$(cat "$f"); export "${f##*/}=$value"; done; : "${WALG_S3_PREFIX:?WALG_S3_PREFIX is required}" "${WALG_LIBSODIUM_KEY:?WALG_LIBSODIUM_KEY is required}"; if [ "$1" = full ]; then export WALG_DELTA_MAX_STEPS=0; fi; exec wal-g backup-push "$PGDATA"' wal-g "$kind"
    values=$(walg backup-list --json --detail | python3 -c 'import json,sys; b=max(json.load(sys.stdin),key=lambda b:(b.get("finish_time") or b["time"],b["backup_name"])); print("incr" if "_D_" in b["backup_name"] else "full",int(b["uncompressed_size"]))')
    set -- $values
    kind=$1 size=$2
    case "$size" in ''|*[!0-9]*) echo 'Invalid WAL-G backup size' >&2; exit 1 ;; esac
    walg delete retain FULL "$retention" --confirm
else
    kind=full
    mkdir -p "$base/pgdump"
    label=$(date -u +%Y%m%dT%H%M%SZ)F
    dump_tmp=$(mktemp "$base/pgdump/.dump.XXXXXX")
    trap 'rm -f "$dump_tmp"' 0
    trap 'exit 1' HUP INT TERM
    compose pg_dump -U app -d app -Fc > "$dump_tmp"
    chmod 0600 "$dump_tmp"
    mv "$dump_tmp" "$base/pgdump/$label.dump"
    size=$(wc -c < "$base/pgdump/$label.dump" | tr -d ' ')
    pgdump_prune
fi
finished=$(date +%s)
elapsed=$((finished - started))
if ! write_metrics; then echo 'warning: backup metrics could not be written' >&2; fi
[ "$ok" -eq 1 ]
