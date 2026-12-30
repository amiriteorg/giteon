# shellcheck shell=bash
# Shared by the scripts in this folder. Works with the bash 3.2 that macOS ships.
set -euo pipefail

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
STATE_DIR=${GITEON_STATE_DIR:-$ROOT/.lab}
ENV_FILE=${GITEON_ENV_FILE:-$ROOT/infra/environments/local/lab.env}
IMAGES_FILE=$ROOT/infra/images.lock

export GITEON_SECRETS_DIR=${GITEON_SECRETS_DIR:-$STATE_DIR/secrets}
export GITEON_TLS_DIR=${GITEON_TLS_DIR:-$STATE_DIR/tls}
export GITEON_MONITORING_DIR=${GITEON_MONITORING_DIR:-$STATE_DIR/monitoring}
export GITEON_METRICS_DIR=${GITEON_METRICS_DIR:-$STATE_DIR/metrics}

# shellcheck disable=SC2034 # used by the scripts that source this file
SECRET_NAMES="postgres_admin_password forgejo_db_password giteon_db_password forgejo_secret_key
forgejo_internal_token forgejo_lfs_jwt_secret forgejo_oauth2_jwt_secret"

say() { printf '%s\n' "$*" >&2; }
die() { say "error: $*"; exit 1; }
need() {
  local tool
  for tool in "$@"; do
    command -v "$tool" >/dev/null 2>&1 || die "$tool is required"
  done
}

# Loads KEY=value lines. A variable that is already set wins, so a caller can override one setting.
load_env() {
  local file=$1 line key
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in ''|\#*) continue ;; esac
    key=${line%%=*}
    if [ -z "${!key+x}" ]; then export "$key=${line#*=}"; fi
  done <"$file"
}

load_env "$ENV_FILE"
load_env "$IMAGES_FILE"

# Without the standard port, because browsers and Git leave it out too.
GIT_URL=https://$GIT_HOST:$HTTPS_PORT/
export GIT_URL=${GIT_URL/%:443\//\/}

# Use the lab VM when it exists, unless the caller picked a Docker endpoint.
if [ -z "${DOCKER_HOST:-}${DOCKER_CONTEXT:-}" ] &&
  docker context inspect colima-giteon-lab >/dev/null 2>&1; then
  export DOCKER_CONTEXT=colima-giteon-lab
fi

# A restored copy is never monitored: its alerts would look like those of the real instance.
monitored() { [ "${GITEON_MONITORING:-off}" = on ] && [ "${GITEON_ISOLATED:-no}" != yes ]; }

# The project is named explicitly, because COMPOSE_PROJECT_NAME would otherwise win over the name that the
# scripts check before they delete anything.
compose() {
  local files=(--project-name "$GITEON_PROJECT" -f "$ROOT/infra/compose/compose.yaml")
  if [ "${GITEON_EDGE:-on}" = on ]; then files+=(-f "$ROOT/infra/compose/compose.edge.yaml"); fi
  if [ "${GITEON_ISOLATED:-no}" = yes ]; then files+=(-f "$ROOT/infra/compose/compose.isolated.yaml"); fi
  if monitored; then
    files+=(-f "$ROOT/infra/compose/compose.monitoring.yaml")
    MONITORING_CONFIG_SHA256=$(cd "$ROOT/infra/config" &&
      find prometheus alertmanager blackbox grafana -type f | LC_ALL=C sort | tr '\n' '\0' | xargs -0 cat | sha256 | cut -d' ' -f1)
    export MONITORING_CONFIG_SHA256
  fi
  if [ -n "${GITEON_COMPOSE_OVERRIDE:-}" ]; then files+=(-f "$GITEON_COMPOSE_OVERRIDE"); fi # for tests
  # A new certificate or route has to recreate the edge, which reads both only at the start.
  if [ -s "$GITEON_TLS_DIR/edge.crt" ]; then
    EDGE_FILES_SHA256=$(sha256 "$GITEON_TLS_DIR/edge.crt" "$ROOT"/infra/config/traefik/* | cut -d' ' -f1 | tr '\n' -)
    export EDGE_FILES_SHA256
  fi
  if docker compose version >/dev/null 2>&1; then
    docker compose "${files[@]}" "$@"
  else
    docker-compose "${files[@]}" "$@"
  fi
}

# Runs a command silently, but shows everything it printed if it fails.
quietly() {
  local out
  if ! out=$("$@" 2>&1); then printf '%s\n' "$out" >&2; return 1; fi
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$@"; else shasum -a 256 "$@"; fi
}

random_hex() { openssl rand -hex "$1"; }

# For the alerts about late and failed backups. None of the files holds more than times and sizes. A problem
# here must not turn a good backup into a failed one.
report() {
  local file=$GITEON_METRICS_DIR/backup-$GITEON_PROJECT-$1.prom
  { mkdir -p "$GITEON_METRICS_DIR" && cat >"$file.new" && chmod 644 "$file.new" && mv -f "$file.new" "$file"; } ||
    say "warning: could not write $file"
}

# --- What a backup records and a restore has to reproduce -------------------------------------------

# Every branch, tag and HEAD in every repository, every LFS object with its real hash, and one hash per
# top-level folder over the names and content of all its files. tmp is left out, as in the backup.
file_inventory() {
  docker run --rm --network none --read-only --cap-drop ALL --user 1000:1000 --entrypoint /bin/sh \
    -v "$1:/data:ro" "$FORGEJO_IMAGE" -euc '
      set -o pipefail
      cd /data
      if [ -d git/repositories ]; then # a new forge has none yet
        find git/repositories -type d -name "*.git" -prune | sort | while read -r repo; do
          printf "ref %s HEAD %s\n" "$repo" "$(git -C "$repo" symbolic-ref HEAD)"
          git -C "$repo" for-each-ref --format="ref $repo %(refname) %(objectname)"
        done
      fi
      ls -A | while read -r entry; do
        [ "$entry" != tmp ] || continue
        list=$(find "$entry" -type f -exec sha256sum {} + | sort -k 2)
        printf "%s\n" "$list" | sed -nE "/^[0-9a-f]+  (git|data)\/lfs\/tmp\//d; s/^([0-9a-f]+  (git|data)\/lfs\/)/lfs \1/p"
        printf "files %s %s %s\n" "$entry" "$(printf "%s" "$list" | grep -c "" || true)" "$(printf "%s" "$list" | sha256sum | cut -d" " -f1)"
      done'
}

# Row count and an order-independent hash for every table.
database_inventory() {
  local container=$1 db=$2
  docker exec -i -u postgres "$container" psql -v ON_ERROR_STOP=1 -qAt -F ' ' -d "$db" <<'SQL'
SELECT format('SELECT %L, %L, count(*), coalesce(sum(hashtextextended(t::text, 0)::numeric), 0) FROM %I.%I t',
              current_database(), tablename, schemaname, tablename)
FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema') ORDER BY tablename \gexec
SQL
}
