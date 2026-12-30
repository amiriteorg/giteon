#!/bin/bash
# Restores a backup into a new, isolated project and proves that it matches the original.
#
# It never touches an existing project: the target must have no volumes yet. The restored copy has no
# published ports and no route out. Putting it into service is a separate, manual decision; see
# docs/runbooks/backup-and-restore.md.
set -euo pipefail

[ $# -eq 1 ] || { echo "usage: restore.sh <backup folder>   (GITEON_RESTORE_PROJECT names the target)" >&2; exit 2; }
backup=$(cd -- "$1" && pwd)

here=$(cd -- "$(dirname -- "$0")" && pwd)
export GITEON_PROJECT=${GITEON_RESTORE_PROJECT:-giteon-restore}
source_state=${GITEON_STATE_DIR:-$here/../../.lab}
export GITEON_STATE_DIR=${GITEON_RESTORE_STATE_DIR:-$source_state/$GITEON_PROJECT}
export GITEON_EDGE=off GITEON_ISOLATED=yes
export EDGE_SUBNET=${GITEON_RESTORE_SUBNET:-172.30.11.0/24}
export EDGE_DYNAMIC_RANGE=${EDGE_SUBNET%.*}.128/25 EDGE_PROXY_IP=${EDGE_SUBNET%.*}.2
unset GITEON_SECRETS_DIR GITEON_TLS_DIR GITEON_METRICS_DIR GITEON_MONITORING_DIR
# shellcheck source=infra/scripts/lib.sh
. "$here/lib.sh"

KEYS=${GITEON_BACKUP_KEYS_DIR:-$source_state/backup-keys}
IDENTITY=${GITEON_BACKUP_IDENTITY:-$KEYS/age-identity.txt}
need docker age jq openssl ssh-keygen
started=$(date -u +%s)

# 1. Trust nothing in the folder until its signature and checksums hold.
[ -s "$KEYS/allowed_signers" ] || die "$KEYS/allowed_signers is missing"
[ -s "$IDENTITY" ] || die "the age identity $IDENTITY is missing"
ssh-keygen -q -Y verify -f "$KEYS/allowed_signers" -I giteon-backup -n giteon-backup \
  -s "$backup/manifest.json.sig" <"$backup/manifest.json" >/dev/null 2>&1 || die "the manifest signature is not valid"
[ "$(jq -r .format "$backup/manifest.json")" = giteon-backup/2 ] || die "unknown backup format"
for name in forgejo.pgdump.age giteon.pgdump.age forgejo-data.tar.age secrets.tar.age inventory.txt.age; do
  want=$(jq -r --arg n "$name" '.files[] | select(.name == $n) | .sha256' "$backup/manifest.json")
  [ -n "$want" ] || die "$name is not in the manifest"
  [ "$(sha256 "$backup/$name" | cut -d' ' -f1)" = "$want" ] || die "$name does not match the manifest"
done
for image in forgejo postgres; do
  name=$(printf '%s' "$image" | tr '[:lower:]' '[:upper:]')_IMAGE
  want=$(jq -r ".images.$image" "$backup/manifest.json")
  [ "${!name}" = "$want" ] || die "the backup was made with $want; set $name to it, restore, and upgrade afterwards"
done

# 2. Never write over something that exists.
for volume in postgres-data forgejo-data; do
  ! docker volume inspect "${GITEON_PROJECT}_$volume" >/dev/null 2>&1 || die "${GITEON_PROJECT}_$volume already exists"
done
[ ! -e "$GITEON_SECRETS_DIR" ] || die "$GITEON_SECRETS_DIR already exists"

open_sealed() { age --decrypt --identity "$IDENTITY" "$backup/$1"; }

say "restoring $(jq -r .generation "$backup/manifest.json") into $GITEON_PROJECT"
(umask 077 && mkdir -p "$GITEON_SECRETS_DIR")
open_sealed secrets.tar.age | tar -C "$GITEON_SECRETS_DIR" -xf -
chmod 444 "$GITEON_SECRETS_DIR"/*

# 3. Databases. The first start creates the roles with the restored passwords.
quietly compose up --detach --wait --wait-timeout 120 postgres || die "PostgreSQL did not start"
postgres=$(compose ps --quiet postgres)
for db in forgejo giteon; do
  open_sealed "$db.pgdump.age" | docker exec -i -u postgres "$postgres" \
    pg_restore --exit-on-error --single-transaction --no-owner --role="$db" --dbname="$db"
done

# 4. Files.
volume=${GITEON_PROJECT}_forgejo-data
quietly compose create forgejo
open_sealed forgejo-data.tar.age | docker run --rm -i --network none --read-only --cap-drop ALL \
  --cap-add CHOWN --cap-add DAC_OVERRIDE --cap-add FOWNER --user 0:0 --entrypoint tar \
  -v "$volume:/data" "$POSTGRES_IMAGE" -C /data --numeric-owner --same-owner -xpf -

# 5. Compare every table, ref, LFS object and file with the original, before the application can change any.
say "comparing with the original"
want=$(open_sealed inventory.txt.age)
got=$(database_inventory "$postgres" forgejo &&
  database_inventory "$postgres" giteon &&
  file_inventory "$volume") || die "could not read the restored data"
if [ "$want" != "$got" ]; then
  diff <(printf '%s\n' "$want") <(printf '%s\n' "$got") | head -20 >&2 || true
  die "the restored data differs from the original"
fi
# Every file has the same content as in the original, so whatever Git or a wrong LFS hash complains about
# was already there. It is reported and does not stop the restore: imported history often has malformed
# commits, and a damaged original needs its backup most. Malformed objects are only counted, so that they
# can't bury a missing or corrupt one.
warnings=$(docker run --rm --network none --read-only --cap-drop ALL --user 1000:1000 --entrypoint /bin/sh \
  -v "$volume:/data:ro" "$FORGEJO_IMAGE" -euc '
    set -o pipefail
    cd /data/git
    if [ -d repositories ]; then
      find repositories -type d -name "*.git" -prune | sort | while read -r repo; do
        out=$(git -C "$repo" fsck --full --no-dangling --no-progress 2>&1) && continue
        printf "%s\n" "$out" | awk -v repo="$repo" "
          /^(error|warning) in (commit|tag|tree|blob) / { if (!n++) first = \$0; next }
          { print repo \": \" \$0 }
          END { if (n) print repo \": \" n \" malformed objects, the first: \" first }"
      done
    fi
    [ -d lfs ] || exit 0
    find lfs -path lfs/tmp -prune -o -type f -print | sort | while read -r f; do
      oid=$(echo "${f#lfs/}" | tr -d /)
      [ "$(sha256sum "$f" | cut -d" " -f1)" = "$oid" ] || echo "LFS object $oid: the content does not match its name"
    done') || die "could not check the repositories"
if [ -n "$warnings" ]; then say "warning: the original already had these problems:"; say "$warnings"; fi

# 6. Start the application on the restored data. Older backups lack the secrets for signing in to Giteon.
again="GITEON_ENV_FILE=$ENV_FILE FORGEJO_IMAGE=$FORGEJO_IMAGE POSTGRES_IMAGE=$POSTGRES_IMAGE \
GITEON_PROJECT=$GITEON_PROJECT GITEON_STATE_DIR=$GITEON_STATE_DIR GITEON_EDGE=off GITEON_ISOLATED=yes \
EDGE_SUBNET=$EDGE_SUBNET EDGE_DYNAMIC_RANGE=$EDGE_DYNAMIC_RANGE EDGE_PROXY_IP=$EDGE_PROXY_IP $here/lab.sh up"
trap '[ $? = 0 ] || say "The restored data is complete and identical, but does not run yet. After the repair, start it with
$again"' EXIT
init_secrets
init_sign_in
quietly compose up --detach --build --wait --wait-timeout 300 || die "the restored instance did not become healthy"
finished=$(date -u +%s)
jq -n --slurpfile m "$backup/manifest.json" --arg project "$GITEON_PROJECT" --argjson seconds $((finished - started)) \
  --argjson tables "$(printf '%s\n' "$want" | grep -cvE '^(ref|lfs|files) ' || true)" \
  --argjson files "$(printf '%s\n' "$want" | awk '$1 == "files" {n += $3} END {print n + 0}')" \
  --arg warnings "$warnings" \
  --argjson refs "$(printf '%s\n' "$want" | grep -c '^ref ' || true)" \
  --argjson lfs "$(printf '%s\n' "$want" | grep -c '^lfs ' || true)" \
  '{generation: $m[0].generation, data_as_of: $m[0].data_as_of, project: $project, restore_seconds: $seconds,
    compared: {tables: $tables, refs: $refs, lfs_objects: $lfs, files: $files},
    warnings: ($warnings | split("\n") | map(select(. != ""))),
    result: (if $warnings == "" then "identical and healthy" else "identical and healthy, with warnings about the original" end)}'
