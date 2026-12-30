# ADR 0005: Monitoring

**2026-12-30. Accepted.** Work package GIT-014.

## Decision

Prometheus collects, Alertmanager sends, Grafana shows. A small command, `giteon-probe`, checks from another
machine. The rules are in `infra/config/prometheus/alerts.yml`, and the
[runbook](../runbooks/alerts.md) says what to do about each.

- **Checks go the way a client goes:** through the edge, by host name, with the certificate verified. One
  check may use nothing but HTTP/3, because browsers hide its failure by falling back.
- **Few alerts.** Each one asks for something to be done. An alert that only follows from another is held
  back.
- **A backup's pause raises nothing** as long as it is shorter than two minutes. A longer one looks like an
  outage, and then backups have to change.
- **Silence is an alarm.** One alert is always active and calls an address every few minutes. It also stops
  for 20 minutes when another alert could not be delivered. A service outside this machine notices the silence.
- **Email, from a Cloudflare Worker** (`infra/alert-mail`). It turns alerts into email and writes when it has heard
  nothing for 15 minutes, then once a day. It runs on neither server, so it notices when either is down. The
  machine that checks from outside has a key of its own, which can't send alerts.
- **Only Grafana has a port,** on an address that is never public. It keeps nothing: the dashboard comes
  from this repository.
- **No private data.** The metrics have service names, status codes and times, but no paths, users or
  repositories. The key for the Worker and its address are files, not settings, and Alertmanager leaves them
  out of its log.
- **Restored copies are not monitored.** Their alerts would look like those of the real instance.

## Limits

- Until the two addresses are set, `lab.sh up` warns that nothing is sent.
- If the Worker or email itself fails, nobody hears of it. Run `lab.sh alert` now and then.
- Alerts are sent from the machine they are about. If it is down, only the missing heartbeat or
  `giteon-probe` tells.
- Prometheus and the program that makes the checks share a network with Forgejo, which can therefore reach
  them. They hold no secrets and can change nothing, and Forgejo refuses to call them for a user's webhook.
- If a receiver answers with an error page that repeats its own address, that page ends up in Alertmanager's
  log.
- The backup alert reads what the backup script reported. It does not notice that a backup was deleted
  later, or that it can't be restored.
- The first error of its kind after a restart is not counted, because Prometheus only sees increases.
- A service that keeps failing for less than two minutes at a time raises nothing if few people use it.
- Not covered: the database's own metrics, the share of HTTP/3 (Traefik's metrics leave the protocol out;
  its access log has it), and queues of runners, which don't exist yet.
- With a shared edge (`GITEON_EDGE=off`), the checks and the edge's metrics have to be pointed at that edge.
  This is not built.
