# Alerts

Tested in the lab only. [ADR 0005](../adr/0005-monitoring.md) explains the design and its limits.

## Set it up

`lab.sh up` starts the monitoring and prints the dashboard's address. On a server, open it through the
private network or an SSH tunnel.

1. Put the address that receives alerts into `.lab/monitoring/alerting/webhook_url`. It gets Alertmanager's
   [webhook format](https://prometheus.io/docs/alerting/latest/configuration/#webhook_config).
2. Put the address of a heartbeat service into `heartbeat_url` in the same folder. The service must run
   elsewhere and raise the alarm when it hears nothing for 15 minutes.
3. Run `infra/scripts/lab.sh alert` and check that the test alert arrives. If it doesn't, the heartbeat stops
   too.
4. On another machine, run the outside check every few minutes:

   ```sh
   go run ./cmd/giteon-probe -ssh git.example.org:22 \
     https://example.org/readyz https://git.example.org/api/healthz
   ```

   It exits with 1 if a check fails. Let its timer call a second heartbeat address only on success.

Both files take effect without a restart. Treat the addresses as secrets.

## What to do

`infra/scripts/lab.sh status` and `lab.sh logs <service>` are the first look for all of them.

| Alert | Meaning | Do this |
|---|---|---|
| `ServiceDown` | A client gets no answer for 2 minutes | `giteond`: it, the database or Forgejo is down. `forge`: Forgejo or the edge. `git-ssh`: Forgejo. If only the first two fail, check whether the certificate has expired. If a backup is running, it takes too long. |
| `Http3Down` | HTTP/3 fails for 5 minutes, HTTP/2 works | Not urgent, clients fall back. Check the edge's log and the buffer sizes in [ADR 0002](../adr/0002-edge-transport.md). This check runs inside the host, so for a blocked UDP port use `giteon-probe`. |
| `ErrorRateHigh` | More than 5% of the requests fail for 4 minutes | Look at the log of the service that the alert names, then PostgreSQL's. |
| `DiskFilling`, `DiskAlmostFull` | Over 70%, over 80% of the space or of the number of files | Find the cause with `docker system df`, `df -i` and `du`. Unused images are safe to remove. Never delete files in Forgejo's or PostgreSQL's volume by hand. |
| `CertificateExpiring` | Less than 14 days left | Renewal has failed. In the lab, `lab.sh up` makes a new certificate. It leaves one from elsewhere alone. |
| `BackupLate` | No backup from the last 26 hours, or none at all | Run `backup.sh` and read its output. Then look at the schedule. For an instance that no longer exists, delete its files in `.lab/metrics`. |
| `BackupFailed` | The last run stopped with an error | Read its output. A second run may be enough. Check that the service is up again. |
| `NotReporting` | A source of data is gone for 5 minutes | Alerts that depend on it can't fire. Restart that service. |
| `Watchdog` | Always active. It goes to the heartbeat service only | Nothing. If it stops, look at Alertmanager's log: an alert could not be delivered, or the monitoring is down. |

`backup.sh` reports a failure only once it has started to work. If its keys are missing, the database is down
or the script is killed, `BackupLate` follows a day later.

## Change a rule

Edit `alerts.yml` and `tests/alerts/alerts_test.yml` together, then run `make monitoring`. `lab.sh up` loads
it. `make lab-test` checks that the data a rule uses exists, and that alerts arrive.
