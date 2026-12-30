#!/bin/bash
# Runs the local lab: PostgreSQL, Forgejo, giteond and the HTTP/3 edge.
set -euo pipefail
# shellcheck source=infra/scripts/lib.sh
. "$(dirname -- "$0")/lib.sh"

usage() {
  cat >&2 <<'USAGE'
usage: lab.sh <command>

  init      create secrets, a private lab CA and an edge certificate (keeps existing ones)
  up        init, build and start everything, and wait until it is healthy
  down      stop the containers and keep the data
  status    show the containers
  logs      follow the logs (add a service name to narrow it down)
  compose   run any other compose command with the lab's settings
  admin     create a site administrator with a one-time password (add a user name)
  destroy   delete the lab's containers and data volumes (needs --yes)
USAGE
  exit 2
}

init_secrets() {
  local name
  (umask 077 && mkdir -p "$GITEON_SECRETS_DIR")
  # The folder is private to the owner. The files inside are readable by all, because each container
  # runs as its own user and sees only the files mounted into it.
  chmod 700 "$STATE_DIR" "$GITEON_SECRETS_DIR"
  for name in $SECRET_NAMES; do
    if [ ! -s "$GITEON_SECRETS_DIR/$name" ]; then
      case "$name" in
        # Forgejo expects JWT secrets as 32 bytes of unpadded base64url.
        *_jwt_secret) openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n' ;;
        *) random_hex 32 | tr -d '\n' ;;
      esac >"$GITEON_SECRETS_DIR/$name"
      say "created secret $name"
    fi
    chmod 444 "$GITEON_SECRETS_DIR/$name"
  done
}

init_tls() {
  (umask 077 && mkdir -p "$GITEON_TLS_DIR")
  chmod 700 "$GITEON_TLS_DIR"
  if [ -s "$GITEON_TLS_DIR/edge.crt" ] &&
    openssl x509 -in "$GITEON_TLS_DIR/edge.crt" -noout -checkend 604800 >/dev/null &&
    openssl x509 -in "$GITEON_TLS_DIR/edge.crt" -noout -text | grep -q "DNS:$GIT_HOST"; then
    return
  fi
  # A throwaway CA for this lab. Clients are pointed at it explicitly; it is never added to the
  # system trust store. Everything is made in a separate folder, so a failure leaves the current files
  # alone, and the CA's key goes away with that folder in any case.
  local d
  d=$(mktemp -d "$GITEON_TLS_DIR/new.XXXXXX")
  # shellcheck disable=SC2064 # the folder's name is fixed now
  trap "rm -rf -- '$d'" EXIT
  quietly openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 90 \
    -subj "/CN=Giteon lab CA" -keyout "$d/ca.key" -out "$d/ca.crt" \
    -addext "basicConstraints=critical,CA:TRUE,pathlen:0" \
    -addext "keyUsage=critical,keyCertSign,cRLSign"
  quietly openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
    -subj "/CN=$GITEON_HOST" -keyout "$d/edge.key" -out "$d/edge.csr"
  printf 'subjectAltName=DNS:%s,DNS:%s\nextendedKeyUsage=serverAuth\nbasicConstraints=critical,CA:FALSE\n' \
    "$GITEON_HOST" "$GIT_HOST" >"$d/edge.ext"
  quietly openssl x509 -req -in "$d/edge.csr" -CA "$d/ca.crt" -CAkey "$d/ca.key" -CAcreateserial \
    -days 60 -extfile "$d/edge.ext" -out "$d/edge.crt"
  chmod 444 "$d/edge.key" "$d/edge.crt" "$d/ca.crt"
  mv -f "$d/edge.key" "$d/edge.crt" "$d/ca.crt" "$GITEON_TLS_DIR/"
  rm -rf -- "$d"
  trap - EXIT
  say "created lab CA and edge certificate"
}

cmd=${1:-}
[ $# -gt 0 ] && shift
need docker openssl
case "$cmd" in
  init) init_secrets; init_tls ;;
  up)
    init_secrets
    init_tls
    compose config --quiet
    compose up --detach --build --wait --wait-timeout 300
    say "ready: https://$GIT_HOST:$HTTPS_PORT/ (CA: $GITEON_TLS_DIR/ca.crt)"
    ;;
  down) compose down ;;
  status) compose ps ;;
  logs) compose logs --follow --tail 100 "$@" ;;
  compose) compose "$@" ;;
  admin)
    # Registration is closed, so this is the only way in. Forgejo asks for a new password and a second
    # factor at the first sign-in. Site administrators can override branch protection: people only,
    # never agents.
    name=${1:-}
    [ -n "$name" ] || die "usage: lab.sh admin <user name>"
    compose exec --no-TTY forgejo forgejo -c /run/forgejo/app.ini admin user create --admin \
      --username "$name" --email "$name@example.invalid" --random-password --random-password-length 24 --must-change-password
    ;;
  destroy)
    [ "${1:-}" = --yes ] || die "this deletes every repository in $GITEON_PROJECT; repeat with --yes"
    case "$GITEON_PROJECT" in giteon-lab|giteon-restore*) ;; *) die "refusing: $GITEON_PROJECT is not a lab" ;; esac
    compose down --volumes --remove-orphans
    ;;
  *) usage ;;
esac
