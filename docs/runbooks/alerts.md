# Alerts

[ADR 0005](../adr/0005-monitoring.md) explains the design and its limits.

## Set it up

`lab.sh up` starts the monitoring and prints the dashboard's address. On a server, open it through the
private network or an SSH tunnel.

Alerts arrive by email, through a Cloudflare Worker in `infra/alert-mail`. The Worker also writes when it has
heard nothing for 15 minutes.

1. Make two keys with `openssl rand -hex 32`. Put them, with the sender and the recipient, into a JSON file
   outside the repository: `FROM`, `TO`, `MONITORING_KEY`, `OUTSIDE_KEY`. The sender's domain needs Cloudflare
   Email Routing, and the recipient must be a verified address there.
2. In `infra/alert-mail`, run `npx wrangler deploy --secrets-file <that file>`. It prints the Worker's address.
3. Fill three files in the folder `monitoring/alerting` of the state, which is `.lab` in the lab:

   | File | Content |
   |---|---|
   | `webhook_url` | The address and `/alerts` |
   | `heartbeat_url` | The address and `/heartbeat/monitoring` |
   | `key` | `MONITORING_KEY` |

   They take effect without a restart. Any other service will do, if it takes Alertmanager's
   [webhook format](https://prometheus.io/docs/alerting/latest/configuration/#webhook_config) and raises the
   alarm after 15 minutes of silence.
4. Run `infra/scripts/lab.sh alert` and check that the test alert arrives. If it doesn't, the heartbeat stops
   too.
5. Stop Alertmanager for 20 minutes with `lab.sh compose stop alertmanager`. An email has to say that the
   monitoring is silent, and another one, after `start`, that it is back.

## Check from outside

Needs a second machine, and a Giteon that is open to it. Build `giteon-probe` with `go build ./cmd/giteon-probe`
and let a systemd timer start this every five minutes:

```ini
[Service]
Type=oneshot
DynamicUser=yes
LoadCredential=header:/etc/giteon-probe/header
ExecStart=/usr/local/bin/giteon-probe -ssh git.example.org:22 https://example.org/readyz https://git.example.org/api/healthz
# Runs only if every check succeeded.
ExecStartPost=/usr/bin/curl -fsS --retry 2 -X POST -H @%d/header https://<the Worker>/heartbeat/outside
```

The file `header` holds `Authorization: Bearer ` and `OUTSIDE_KEY`, and only root can read it. That key can't
send alerts. The first call starts the clock, so don't make it before the timer runs.

## What to do

`infra/scripts/lab.sh status` and `lab.sh logs <service>` are the first look for all of them.

| Alert | Meaning | Do this |
|---|---|---|
| `ServiceDown` | A client gets no answer for 2 minutes | `giteond`: it, the database or Forgejo is down. `forge`: Forgejo or the edge. `git-ssh`: Forgejo. If only the first two fail, check whether the certificate has expired. If a backup is running, it takes too long. |
| `Http3Down` | HTTP/3 fails for 5 minutes, HTTP/2 works | Not urgent, clients fall back. Check the edge's log and the buffer sizes in [ADR 0002](../adr/0002-edge-transport.md). This check runs inside the host, so for a blocked UDP port use `giteon-probe`. |
| `ErrorRateHigh` | More than 5% of the requests fail for 4 minutes | Look at the log of the service that the alert names, then PostgreSQL's. |
| `DiskFilling`, `DiskAlmostFull` | Over 70%, over 80% of the space or of the number of files | Find the cause with `docker system df`, `df -i` and `du`. Unused images are safe to remove. Never delete files in Forgejo's or PostgreSQL's volume by hand. |
| `CertificateExpiring` | Less than 14 days left | Renewal has failed. On an open server, see `giteon lab logs traefik`, and restart Traefik after the repair. Elsewhere `lab.sh up` makes a new certificate, but leaves one that it didn't make alone. |
| `BackupLate` | No backup from the last 26 hours, or none at all | Run `backup.sh` and read its output. Then look at the schedule. For an instance that no longer exists, delete its files in `.lab/metrics`. |
| `BackupFailed` | The last run stopped with an error | Read its output. A second run may be enough. Check that the service is up again. |
| `BackupNotCopied` | No backup from the last 26 hours has reached the other storage | Run `offsite.sh push` and read its output. Is the access key still valid? |
| `NotReporting` | A source of data is gone for 5 minutes | Alerts that depend on it can't fire. Restart that service. |
| `HeartbeatFailed` | The heartbeat service refuses the calls or can't be reached | Check `heartbeat_url` and `key`, then Alertmanager's log. |
| `Watchdog` | Always active. It goes to the heartbeat service only | Nothing. If it stops, look at Alertmanager's log: an alert could not be delivered, or the monitoring is down. |

`backup.sh` reports a failure only once it has started to work. If its keys are missing, the database is down
or the script is killed, `BackupLate` follows a day later.

## Change a rule

Edit `alerts.yml` and `tests/alerts/alerts_test.yml` together, then run `make monitoring`. `lab.sh up` loads
it. `make lab-test` checks that the data a rule uses exists, and that alerts arrive.
