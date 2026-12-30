#!/bin/bash
# Keeps copies of the backups in storage where this host can't change or delete them.
# docs/adr/0003-backup-format.md says how that storage has to be set up.
set -euo pipefail
# shellcheck source=infra/scripts/lib.sh
. "$(dirname -- "$0")/lib.sh"

DEST=${GITEON_BACKUP_DIR:-$STATE_DIR/backups}
export RCLONE_CONFIG=${GITEON_OFFSITE_CONFIG:-$STATE_DIR/offsite/rclone.conf}

usage() {
  cat >&2 <<'USAGE'
usage: offsite.sh <command>

  push                          copy the newest backup, and others of the last week that are not there yet
  list                          show what is there, and since when
  fetch <generation> <folder>   get one, for restore.sh

The storage is the remote "offsite" in $GITEON_OFFSITE_CONFIG, a configuration file for rclone.
USAGE
  exit 2
}

copied() { report last-copy <<<"giteon_backup_copied_data_as_of_timestamp_seconds{project=\"$GITEON_PROJECT\"} $1"; }
# If not even the first copy succeeds, the alert needs something to go by.
if [ "${1:-}" = push ] && [ ! -e "$GITEON_METRICS_DIR/backup-$GITEON_PROJECT-last-copy.prom" ]; then copied 0; fi

need rclone jq
[ $# -gt 0 ] || usage
[ -s "$RCLONE_CONFIG" ] || die "$RCLONE_CONFIG is missing"
case "$1" in
  push)
    [ $# -eq 1 ] || usage
    # The name of an unfinished backup ends in .partial.
    names=$(cd "$DEST" && find . -mindepth 1 -maxdepth 1 -type d -name '*Z-??????' | cut -c3- | sort -r)
    [ -n "$names" ] || die "there is no backup in $DEST"
    newest=${names%%$'\n'*}
    manifest=$DEST/$newest/manifest.json
    as_of=$(jq -er '.data_as_of | fromdate' "$manifest")
    sums=$(jq -er '.files[] | "\(.sha256)  \(.name)"' "$manifest")
    (cd "$DEST/$newest" && quietly sha256 -c - <<<"$sums") || die "$newest does not match its manifest"
    rclone copy --immutable "$DEST/$newest" "offsite:$newest"
    quietly rclone check --one-way "$DEST/$newest" "offsite:$newest" || die "the copy of $newest is not complete"
    copied "$as_of"
    say "copied $newest"
    # Whatever was missed in the last week. Not the older ones, because the storage has deleted them on purpose.
    since=$(jq -nr 'now - 7 * 86400 | strftime("%Y%m%dT%H%M%SZ")')
    for name in $names; do
      if [[ $name > $since ]]; then rclone copy --immutable "$DEST/$name" "offsite:$name"; fi
    done
    ;;
  list)
    # The storage's own time, because whoever controls the server chooses the name.
    say "uploaded (UTC)       backup"
    TZ=UTC rclone lsf -R --files-only --include '/*Z-??????/manifest.json' --use-server-modtime --format tp --separator '  ' offsite: | sed 's|/manifest.json$||' | sort -k 3
    ;;
  fetch)
    [ $# -eq 3 ] || usage
    found=$(rclone lsf "offsite:$2/" --include /manifest.json) || die "could not read the storage"
    [ -n "$found" ] || die "there is no $2"
    rclone copy --immutable "offsite:$2" "$3/$2"
    printf '%s\n' "$3/$2"
    ;;
  *) usage ;;
esac
