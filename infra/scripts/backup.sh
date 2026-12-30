#!/bin/bash
# Takes one coherent, encrypted and signed backup of an instance: both databases, all repository and
# object files, and the secrets needed to run them.
#
# Forgejo and giteond are stopped while data is copied, because the database and the repositories
# only match each other when nothing is writing. They are started again even if a step fails. If
# something else starts them in between, the backup is not signed.
set -euo pipefail
# shellcheck source=infra/scripts/lib.sh
. "$(dirname -- "$0")/lib.sh"

DEST=${GITEON_BACKUP_DIR:-$STATE_DIR/backups}
KEYS=${GITEON_BACKUP_KEYS_DIR:-$STATE_DIR/backup-keys}

usage() {
  cat >&2 <<'USAGE'
usage: backup.sh [create|keys]

  create   take a backup and print its folder (default)
  keys     create lab backup keys: an age identity for decryption and an SSH key for signing.
           Outside a lab, make them elsewhere, keep the age identity offline, and put only
           recipients.txt, signing_key and allowed_signers on this host.
USAGE
  exit 2
}

make_keys() {
  (umask 077 && mkdir -p "$KEYS")
  if [ ! -s "$KEYS/recipients.txt" ]; then
    (umask 077 && age-keygen -o "$KEYS/age-identity.txt" 2>/dev/null)
    age-keygen -y "$KEYS/age-identity.txt" >"$KEYS/recipients.txt"
  fi
  if [ ! -s "$KEYS/signing_key" ]; then
    ssh-keygen -q -t ed25519 -N '' -C giteon-backup -f "$KEYS/signing_key"
    printf 'giteon-backup namespaces="giteon-backup" %s\n' "$(cut -d' ' -f1,2 "$KEYS/signing_key.pub")" >"$KEYS/allowed_signers"
  fi
  say "backup keys are in $KEYS"
}

need docker age jq ssh-keygen openssl
case "${1:-create}" in
  keys) make_keys; exit ;;
  create) ;;
  *) usage ;;
esac
for f in recipients.txt signing_key; do
  [ -s "$KEYS/$f" ] || die "$KEYS/$f is missing; run 'backup.sh keys' in a lab, or provide it"
done

postgres=$(compose ps --quiet postgres)
[ -n "$postgres" ] || die "PostgreSQL is not running in $GITEON_PROJECT"
volume=${GITEON_PROJECT}_forgejo-data
docker volume inspect "$volume" >/dev/null || die "no volume $volume"

generation=$(date -u +%Y%m%dT%H%M%SZ)-$(random_hex 3)
work=$DEST/$generation.partial

seal() { age --encrypt --recipients-file "$KEYS/recipients.txt" --output "$work/$1"; }

# For the alerts about late and failed backups. Neither file holds more than times and sizes. A problem
# here must not turn a good backup into a failed one.
report() {
  local file=$GITEON_METRICS_DIR/backup-$GITEON_PROJECT-$1.prom
  { mkdir -p "$GITEON_METRICS_DIR" && cat >"$file.new" && chmod 644 "$file.new" && mv -f "$file.new" "$file"; } ||
    say "warning: could not write $file"
}

stopped=no
complete=no
finish() {
  local status=$?
  # Nothing may cut this short: no signal, and no message that can't be written because the terminal is gone.
  trap '' HUP INT TERM
  set +e
  if [ "$stopped" = yes ]; then
    say "starting the service again"
    # In a process group of its own, because Compose would obey a second Ctrl-C.
    set -m
    restart &
    wait $! || { say "error: the service did not come back; run lab.sh up"; status=1; }
    set +m
  fi
  if [ -d "$work" ]; then say "incomplete backup left in $work"; fi
  rmdir "$lock"
  # bash 3.2 keeps text that it could not write, and would put it into the report. This throws it away.
  printf '\n' >/dev/null
  # Not taken from the status, which can be 0 after a signal.
  report last-run <<METRICS
giteon_backup_last_run_timestamp_seconds{project="$GITEON_PROJECT"} $(date -u +%s)
giteon_backup_last_run_success{project="$GITEON_PROJECT"} $([ "$complete" = yes ] && echo 1 || echo 0)
METRICS
  exit "$status"
}
# An interrupted stop goes on in Docker, and a start would skip a container that is still stopping.
restart() {
  quietly compose stop forgejo giteond
  quietly compose start --wait forgejo giteond
}

# Signals wait until it is clear whose lock it is. A closed pipe stays an ordinary write error.
trap '' HUP INT PIPE TERM
lock=$STATE_DIR/$GITEON_PROJECT.backup-lock
if ! problem=$(mkdir "$lock" 2>&1); then
  [ ! -d "$lock" ] || die "another backup of $GITEON_PROJECT is running. If one was killed, remove $lock"
  die "$problem"
fi
trap finish EXIT
trap 'exit 130' HUP INT TERM
(umask 077 && mkdir -p "$work")

# Which containers can write, whether they run, and when they last started.
writers() {
  compose ps --all --quiet forgejo giteond | sort |
    xargs docker inspect --format '{{.Id}} running={{.State.Running}} {{.State.StartedAt}}'
}

forgejo_version=$(docker exec "$(compose ps --quiet forgejo)" forgejo --version | awk '{print $3}')
postgres_version=$(docker exec "$postgres" postgres --version | awk '{print $3}')

say "stopping writers"
quiesced_from=$(date -u +%s)
stopped=yes
quietly compose stop forgejo giteond
at_rest=$(writers)
case "$at_rest" in *running=true*) die "Forgejo or giteond is running again" ;; esac
# Clients only: PostgreSQL's own maintenance also shows up here.
clients=$(docker exec -u postgres "$postgres" psql -qAt -d postgres -c \
  "SELECT count(*) FROM pg_stat_activity WHERE datname IN ('forgejo', 'giteon') AND backend_type = 'client backend'")
[ "$clients" = 0 ] || die "$clients database connections are still open"

say "copying databases, files and secrets"
# Chained with &&, because bash ignores `set -e` inside $(...).
inventory=$(database_inventory "$postgres" forgejo &&
  database_inventory "$postgres" giteon &&
  file_inventory "$volume")
printf '%s\n' "$inventory" | seal inventory.txt.age
for db in forgejo giteon; do
  docker exec -u postgres "$postgres" pg_dump --format=custom --compress=zstd:3 --dbname="$db" | seal "$db.pgdump.age"
done
docker run --rm --network none --read-only --cap-drop ALL --user 1000:1000 --entrypoint tar \
  -v "$volume:/data:ro" "$POSTGRES_IMAGE" -C /data --numeric-owner --exclude=./tmp -cf - . | seal forgejo-data.tar.age
# shellcheck disable=SC2086 # a list of names
tar -C "$GITEON_SECRETS_DIR" -cf - $SECRET_NAMES | seal secrets.tar.age
[ "$(writers)" = "$at_rest" ] || die "Forgejo or giteond was started during the copy, so its parts may not match"

say "starting the service again"
quietly compose start --wait forgejo giteond
stopped=no
quiesced_to=$(date -u +%s)

file_list=$(cd "$work" && for f in *.age; do
  jq -n --arg name "$f" --arg sha256 "$(sha256 "$f" | cut -d' ' -f1)" --argjson bytes "$(wc -c <"$f")" \
    '{name: $name, sha256: $sha256, bytes: $bytes}'
done | jq -s .)
jq -n --arg generation "$generation" --arg project "$GITEON_PROJECT" --argjson files "$file_list" \
  --arg from "$quiesced_from" --arg to "$quiesced_to" --arg forgejo "$forgejo_version" --arg postgres "$postgres_version" \
  --arg forgejo_image "$FORGEJO_IMAGE" --arg postgres_image "$POSTGRES_IMAGE" \
  --arg inventory "$(printf '%s\n' "$inventory" | sha256 | cut -d' ' -f1)" '{
    format: "giteon-backup/2", generation: $generation, project: $project,
    data_as_of: ($from | tonumber | todate), write_downtime_seconds: (($to | tonumber) - ($from | tonumber)),
    versions: {forgejo: $forgejo, postgres: $postgres}, images: {forgejo: $forgejo_image, postgres: $postgres_image},
    inventory_sha256: $inventory, files: $files}' >"$work/manifest.json"
ssh-keygen -q -Y sign -n giteon-backup -f "$KEYS/signing_key" "$work/manifest.json" 2>/dev/null
mv "$work" "$DEST/$generation"
complete=yes
report last-success <<METRICS
giteon_backup_data_as_of_timestamp_seconds{project="$GITEON_PROJECT"} $quiesced_from
giteon_backup_write_downtime_seconds{project="$GITEON_PROJECT"} $((quiesced_to - quiesced_from))
giteon_backup_size_bytes{project="$GITEON_PROJECT"} $(jq '[.files[].bytes] | add' "$DEST/$generation/manifest.json")
METRICS
say "backup complete; writes were blocked for $((quiesced_to - quiesced_from))s"
printf '%s\n' "$DEST/$generation"
