#!/bin/bash
# Runs the local lab: PostgreSQL, Forgejo, giteond, the HTTP/3 edge and the monitoring.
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
  alert     send the owner a test alert, to see that it arrives
  admin     create a site administrator with a one-time password (add a user name)
  sign-out-everybody
            end every session in Giteon and every token that the forge gave to it (needs --yes)
  destroy   delete the lab's containers and data volumes (needs --yes)
USAGE
  exit 2
}

init_tls() {
  (umask 077 && mkdir -p "$GITEON_TLS_DIR")
  chmod 700 "$GITEON_TLS_DIR"
  local issuer
  if issuer=$(openssl x509 -in "$GITEON_TLS_DIR/edge.crt" -noout -issuer 2>/dev/null) &&
    [[ $issuer != *"Giteon lab CA"* ]]; then
    say "keeping $GITEON_TLS_DIR/edge.crt, which was not made here"
    return
  fi
  if [ -s "$GITEON_TLS_DIR/edge.crt" ] &&
    openssl x509 -in "$GITEON_TLS_DIR/edge.crt" -noout -checkend $((21 * 86400)) >/dev/null &&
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

# What to probe, and where alerts go. Both are used without a restart.
init_monitoring() {
  local name targets=$GITEON_MONITORING_DIR/targets alerting=$GITEON_MONITORING_DIR/alerting
  mkdir -p "$targets" "$alerting" "$GITEON_METRICS_DIR"
  chmod 755 "$targets" "$alerting" "$GITEON_METRICS_DIR"
  # Through the edge, under the names that clients use.
  cat >"$targets/probes.json.new" <<JSON
[
  {"targets": ["https://traefik:8443/readyz"], "labels": {"probe": "giteond", "__param_module": "https", "__param_hostname": "$GITEON_HOST"}},
  {"targets": ["https://traefik:8443/api/healthz"], "labels": {"probe": "forge", "__param_module": "https", "__param_hostname": "$GIT_HOST"}},
  {"targets": ["https://traefik:8443/healthz"], "labels": {"probe": "http3", "__param_module": "http3", "__param_hostname": "$GITEON_HOST"}},
  {"targets": ["forgejo:2222"], "labels": {"probe": "git-ssh", "__param_module": "ssh"}}
]
JSON
  chmod 644 "$targets/probes.json.new"
  mv -f "$targets/probes.json.new" "$targets/probes.json"
  for name in webhook_url heartbeat_url; do
    [ -s "$alerting/$name" ] || printf '%s\n' "$NOWHERE" >"$alerting/$name"
    chmod 644 "$alerting/$name"
    [ "$(cat "$alerting/$name")" != "$NOWHERE" ] || say "warning: alerts go nowhere until $alerting/$name holds a URL"
  done
  # Sent to both as "Authorization: Bearer <key>". Alertmanager needs the file even if nobody asks for a key.
  [ -s "$alerting/key" ] || echo none >"$alerting/key"
  chmod 644 "$alerting/key"
}
NOWHERE=http://127.0.0.1:9/not-configured

cmd=${1:-}
[ $# -gt 0 ] && shift
need docker jq openssl
case "$cmd" in
  init) init_secrets; init_tls; init_monitoring ;;
  up)
    init_secrets
    init_tls
    init_monitoring
    compose config --quiet
    init_sign_in
    compose up --detach --build --wait --wait-timeout 300
    say "ready: $GIT_URL (CA: $GITEON_TLS_DIR/ca.crt)"
    if monitored; then say "dashboard: http://$GRAFANA_BIND_ADDRESS:$GRAFANA_PORT/ (user admin, password in $GITEON_SECRETS_DIR/grafana_admin_password)"; fi
    ;;
  down) compose down ;;
  status) compose ps ;;
  logs) compose logs --follow --tail 100 "$@" ;;
  compose) compose "$@" ;;
  alert)
    compose exec --no-TTY alertmanager amtool --alertmanager.url=http://127.0.0.1:9093 alert add TestAlert \
      severity=critical --annotation='summary="A test, nothing is wrong"'
    say "sent; it should arrive within a minute"
    ;;
  admin)
    # Registration is closed, so this is the only way in. Forgejo asks for a new password and a second
    # factor at the first sign-in. Site administrators can override branch protection: people only,
    # never agents.
    name=${1:-}
    [ -n "$name" ] || die "usage: lab.sh admin <user name>"
    compose exec --no-TTY forgejo forgejo -c /run/forgejo/app.ini admin user create --admin \
      --username "$name" --email "$name@example.invalid" --random-password --random-password-length 24 --must-change-password
    ;;
  sign-out-everybody)
    # Also against somebody who has copies of the secrets. If this stops halfway, run it again.
    [ "${1:-}" = --yes ] || die "everybody will have to sign in and consent again; repeat with --yes"
    quietly compose up --detach --wait --wait-timeout 300 forgejo || die "Forgejo did not start, and nothing has changed"
    # Forgejo signs the tokens for Giteon with this key, and makes a new one when it starts.
    compose exec --no-TTY forgejo rm -f /var/lib/gitea/jwt/private.pem
    for name in $SIGNING_SECRET_NAMES; do make_secret "$name"; done
    quietly compose stop giteond forgejo
    quietly compose start --wait forgejo || die "Forgejo did not start again"
    # Whoever has the token of such an account can get new secrets for its registration, and people have consented to
    # that. So the accounts go, and "up" makes a new one.
    accounts=$(own_accounts) || die "Forgejo does not list its accounts"
    # An administrator may have changed the address of a current one, but its token tells. curl ends with 22 if
    # Forgejo refuses the token; any other failure is no answer.
    current=
    for token in "$(cat "$GITEON_SECRETS_DIR/giteon_forge_token" 2>/dev/null)" "$(cut -d: -f2 "$GITEON_SECRETS_DIR/giteon_writer" 2>/dev/null)"; do
      name=$(forge_api_with "$token" GET /user 2>/dev/null) || [ $? = 22 ] || die "Forgejo does not answer"
      current=$current$'\n'$(printf '%s' "$name" | jq -r .login)
    done
    kept=
    for name in $(printf '%s\n' "$accounts" "$current" | sort -u); do quietly forge_users delete --username "$name" || kept="$kept $name"; done
    [ -z "$kept" ] || die "Forgejo does not delete$kept, which looks like an account of Giteon's own. Don't leave it at this:
whoever has its token can still act as other people. If it owns packages, delete them. If an organization has it as a
member, remove it there. If it is a person's, change its email address. Then run this again. Giteon stays off until then."
    exec "$0" up
    ;;
  destroy)
    [ "${1:-}" = --yes ] || die "this deletes every repository in $GITEON_PROJECT; repeat with --yes"
    case "$GITEON_PROJECT" in giteon-lab|giteon-restore*) ;; *) die "refusing: $GITEON_PROJECT is not a lab" ;; esac
    compose down --volumes --remove-orphans
    ;;
  *) usage ;;
esac
