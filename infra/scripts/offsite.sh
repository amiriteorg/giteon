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

  push                          copy the finished backups of the last week that are not there yet
  list                          show what is there
  fetch <generation> <folder>   get one, for restore.sh

The storage is the remote "offsite" in $GITEON_OFFSITE_CONFIG, a configuration file for rclone.
USAGE
  exit 2
}

need rclone jq
[ $# -gt 0 ] || usage
[ -s "$RCLONE_CONFIG" ] || die "$RCLONE_CONFIG is missing"
case "$1" in
  push)
    [ $# -eq 1 ] || usage
    copied() { report last-copy <<<"giteon_backup_copied_data_as_of_timestamp_seconds{project=\"$GITEON_PROJECT\"} $1"; }
    # If not even the first copy succeeds, the alert needs something to go by.
    [ -e "$GITEON_METRICS_DIR/backup-$GITEON_PROJECT-last-copy.prom" ] || copied 0
    # The name of an unfinished backup ends in .partial.
    newest=$(find "$DEST" -mindepth 1 -maxdepth 1 -type d -name '*Z-??????' | sort | tail -n 1)
    [ -n "$newest" ] || die "there is no backup in $DEST"
    # Not the older ones, because the storage has deleted them on purpose.
    rclone copy --immutable --max-age 7d --exclude '*.partial/**' "$DEST" offsite:
    quietly rclone check --one-way "$newest" "offsite:${newest##*/}" || die "the copy of ${newest##*/} is not complete"
    copied "$(jq '.data_as_of | fromdate' "$newest/manifest.json")"
    say "copied ${newest##*/}"
    ;;
  list) rclone lsf --dirs-only offsite: ;;
  fetch)
    [ $# -eq 3 ] || usage
    # rclone would create an empty folder for a name that doesn't exist.
    rclone lsf "offsite:$2/manifest.json" >/dev/null 2>&1 || die "there is no $2"
    rclone copy --immutable "offsite:$2" "$3/$2"
    printf '%s\n' "$3/$2"
    ;;
  *) usage ;;
esac
