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
export GITEON_FORGE_TEMPLATES_DIR=$STATE_DIR/forge-templates

# Made here.
SECRET_NAMES="postgres_admin_password forgejo_db_password giteon_db_password forgejo_secret_key
forgejo_internal_token forgejo_lfs_jwt_secret forgejo_oauth2_jwt_secret giteon_token_key"
# Those of them that only sign or check something for a while, so a new one loses nothing that is stored.
# shellcheck disable=SC2034
SIGNING_SECRET_NAMES="forgejo_internal_token forgejo_lfs_jwt_secret forgejo_oauth2_jwt_secret giteon_token_key"
# Given out by Forgejo, see init_sign_in. They may be missing.
# shellcheck disable=SC2034 # used by the scripts that source this file
FORGE_SECRET_NAMES="giteon_forge_token giteon_oauth_client giteon_reader"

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
GIT_URL=https://$GIT_HOST:$HTTPS_PORT/ GITEON_URL=https://$GITEON_HOST:$HTTPS_PORT/
export GIT_URL=${GIT_URL/%:443\//\/} GITEON_URL=${GITEON_URL/%:443\//\/}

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
  # The same for giteond. Before init_sign_in, some of these files don't exist.
  GITEOND_FILES_SHA256=$({ cat "$GITEON_SECRETS_DIR"/giteon_{oauth_client,token_key,reader} 2>/dev/null || true; } | sha256 | cut -d' ' -f1)
  export GITEOND_FILES_SHA256
  # And for the forge, whose pages link to Giteon.
  local part file
  for part in links tabs; do
    file=$GITEON_FORGE_TEMPLATES_DIR/extra_$part.tmpl
    if [ "$(cat "$file" 2>/dev/null)" != "$("forge_$part")" ]; then
      { mkdir -p "$GITEON_FORGE_TEMPLATES_DIR" && "forge_$part" >"$file.$$" && chmod 755 "$GITEON_FORGE_TEMPLATES_DIR" &&
        chmod 644 "$file.$$" && mv -f "$file.$$" "$file"; } 2>/dev/null || say "warning: could not write $file"
    fi
  done
  FORGE_LOOK_SHA256=$({ find "$ROOT/infra/config/forgejo" "$ROOT/assets/fonts" -type f | LC_ALL=C sort | tr '\n' '\0' | xargs -0 cat && forge_links && forge_tabs; } | sha256 | cut -d' ' -f1)
  export FORGE_LOOK_SHA256
  if docker compose version >/dev/null 2>&1; then
    docker compose "${files[@]}" "$@"
  else
    docker-compose "${files[@]}" "$@"
  fi
}

# What Giteon adds to the forge's bar, and to its pages about a repository.
forge_links() { printf '<a class="item" href="%sagents">Agents</a>\n' "$GITEON_URL"; }
forge_tabs() {
  printf '{{if .IsSigned}}<a class="item" href="%srepositories/{{.Repository.ID}}">{{svg "octicon-git-branch"}} Open work</a>{{end}}\n' "$GITEON_URL"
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

# --- Secrets ------------------------------------------------------------------------------------------

# Stores standard input. The folder is private to the owner. The files inside are readable by all, because each
# container runs as its own user and sees only the files mounted into it.
store_secret() {
  local file=$GITEON_SECRETS_DIR/$1
  { cat >"$file.new" && [ -s "$file.new" ] && chmod 444 "$file.new" && mv -f "$file.new" "$file"; } || die "could not store $1"
  say "created secret $1"
}

make_secret() {
  case "$1" in
    # Forgejo expects JWT secrets as 32 bytes of unpadded base64url.
    *_jwt_secret) openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n' ;;
    *) random_hex 32 | tr -d '\n' ;;
  esac | store_secret "$1"
}

init_secrets() {
  local name
  (umask 077 && mkdir -p "$GITEON_SECRETS_DIR")
  chmod 700 "$STATE_DIR" "$GITEON_SECRETS_DIR"
  # A backup leaves the Grafana password out, because a restored copy has no Grafana.
  for name in $SECRET_NAMES grafana_admin_password; do
    [ -s "$GITEON_SECRETS_DIR/$name" ] || make_secret "$name"
  done
}

forge_users() { compose exec --no-TTY forgejo forgejo -c /run/forgejo/app.ini admin user "$@"; }

# The accounts that init_sign_in made, also under earlier names, by their email address. A person can take such an
# address too, so this is good enough for deleting them, and not for trusting them.
own_accounts() { forge_users list 2>/dev/null | awk '$3 ~ /@giteond\.invalid$/ {print $2}'; }

# Calls Forgejo's API as Giteon's own account: method, path, and JSON to send.
forge_api() { forge_api_with "$(cat "$GITEON_SECRETS_DIR/giteon_forge_token")" "$@"; }

# The same with another token. It goes through standard input, so no process list shows it.
forge_api_with() {
  local token=$1
  shift
  printf 'header = "Authorization: token %s"\n' "$token" |
    compose exec --no-TTY forgejo curl --config - --silent --show-error --fail --max-time 30 --request "$1" \
      --header 'Content-Type: application/json' ${3:+--data "$3"} "http://127.0.0.1:3000/api/v1$2"
}

# People sign in to Giteon with their Forgejo account, so Forgejo has to know Giteon as an OAuth application.
# It belongs to an ordinary account without any repository, whose password nobody knows. If this fails, the
# giteond that was running goes on.
init_sign_in() {
  local created apps app id data reader account=${GITEON_FORGE_ACCOUNT:-giteon} callback=${GITEON_URL}auth/callback client=$GITEON_SECRETS_DIR/giteon_oauth_client
  quietly compose up --detach --wait --wait-timeout 300 forgejo || die "Forgejo did not start"
  # A token may also be from an earlier forge, whose data was deleted.
  if [ ! -s "$GITEON_SECRETS_DIR/giteon_forge_token" ] || ! apps=$(forge_api GET /user/applications/oauth2); then
    # This fails if the account exists. Never take a token of such an account: it could be a person's.
    created=$(forge_users create --username "$account" --email "$account@giteond.invalid" \
      --random-password --random-password-length 40 --must-change-password=false \
      --access-token --access-token-name giteond --access-token-scopes write:user 2>/dev/null) || {
      if own_accounts | grep -xF -- "$account" >/dev/null; then
        die "$GITEON_SECRETS_DIR/giteon_forge_token holds no valid token for Giteon's account $account in the forge.
Run lab.sh sign-out-everybody --yes, which makes both anew. Everybody then has to sign in again."
      fi
      die "Forgejo can't make the account $account. If a person or an organization has that name, set GITEON_FORGE_ACCOUNT to another."
    }
    printf '%s\n' "$created" | sed -nE 's/^Access token was successfully created\.* *([0-9a-f]{40})$/\1/p' | tr -d '\n' |
      store_secret giteon_forge_token
    apps=$(forge_api GET /user/applications/oauth2) || die "Forgejo does not accept its new token"
  fi
  # With a second token, giteond reads the repositories that people share with this account. It never gets the first.
  account=$(forge_api GET /user | jq -er .login) || die "Forgejo does not tell the name of Giteon's account"
  reader=$(cat "$GITEON_SECRETS_DIR/giteon_reader" 2>/dev/null || true)
  # The forge counts the list of pull requests as issues. An older token doesn't reach them, and gets replaced.
  if [ "${reader%%:*}" != "$account" ] || ! forge_api_with "${reader#*:}" GET '/repos/issues/search?limit=1' >/dev/null 2>&1; then
    created=$(forge_users generate-access-token --raw --username "$account" --token-name "reader-$(random_hex 4)" --scopes read:repository,read:issue) ||
      die "Forgejo can't make a token for $account"
    printf '%s:%s' "$account" "$created" | store_secret giteon_reader
  fi
  id=$(cut -d: -f1 "$client" 2>/dev/null || true)
  if [ -n "$id" ] && printf '%s' "$apps" |
    jq -e --arg id "$id" --arg to "$callback" 'any(.client_id == $id and .redirect_uris == [$to])' >/dev/null; then
    return
  fi
  # Each change makes a new secret and ends the old one. After a failure here, the next try must not take the old one
  # for good. But the file has to exist, or giteond couldn't start again after a backup.
  printf unfinished:unfinished | store_secret giteon_oauth_client
  data=$(jq -n --arg to "$callback" '{name: "Giteon", redirect_uris: [$to], confidential_client: true}')
  id=$(printf '%s' "$apps" | jq -r 'map(select(.name == "Giteon"))[0].id // empty')
  if [ -n "$id" ]; then
    app=$(forge_api PATCH "/user/applications/oauth2/$id" "$data")
  else
    app=$(forge_api POST /user/applications/oauth2 "$data")
  fi || die "could not register Giteon with Forgejo"
  printf '%s' "$app" | jq -rj 'select(.client_id and .client_secret) | "\(.client_id):\(.client_secret)"' | store_secret giteon_oauth_client
}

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
