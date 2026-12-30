# Status

**2026-12-30.** The tests ran on one Mac, in the lab VM. The server playbook and the email alerts were also
tried on a real Debian 13 server that is closed to the internet. Nothing is public. Other agents reviewed the
access, transport and backup code twice. The first review found 11 defects, the second 6 in the fixes. For the
monitoring, and for backups that are interrupted, the reviews found 13 and 8, and one of the server playbook and
the email alerts found 9. One of the copies off the server found 10. For the public edge, the first found 7, and
a second one of the fixes found nothing that had to change in them. All are fixed, except for what the ADRs list
as limits. The last fixes to the other parts have tests but no further review. No person has reviewed anything
yet, and the [docket](docket.md) requires that for every package.

| Package | State | What proves it |
|---|---|---|
| GIT-000 Inventory, architecture | Decided | [ADR 0000](adr/0000-architecture-trust-hosting.md). The preflight playbook works on Debian 13 and Ubuntu 26.04. |
| GIT-001 Repository, CI, licenses | Done | `make check` and `make audit`, here and in the GitHub workflow. [License](adr/0004-license.md) |
| GIT-009 Contract with Hostile | **Approved by the owner for both projects** | `TestApproved`, `TestLock`, `TestSchemaVectors`, `TestStates`, `TestOpenAPI`, `TestEventSignatures`, `TestTokenClaims`, `TestReceipts`, `TestSourceSnapshot`, `TestBuildSequence`. Hostile's agent checked it with its own verifier and copied it unchanged. |
| GIT-010 Core services | Done in the lab | `TestPublishedPorts`, `TestDatabaseIsolation`, `TestSecretsStayInFiles`, `TestDataSurvivesRecreation`, `TestProjectNameIsFixed` |
| GIT-011 Edge | Done in the lab. **Opening a server is prepared, but not tried on one** | `TestNegotiatedProtocols`, `TestBrowserUsesHTTP3`, `TestFallbackWhenUDPIsBlocked`, `TestNoEarlyData`, `TestSlowUploadIsNotCutOff`, `TestEdgeTelemetry`, `TestCertificateRenewal`, `TestPublicCertificate`, `TestLimitPerClient`, `TestContainerFirewall` |
| GIT-012 Git, access, review | Done in the lab | `TestPrivateRepositoryAccess`, `TestProtectedBranch`, `TestRegistrationIsClosed`, `TestWebhooksCannotReachInside` |
| GIT-013 Backup and restore | Works, runs daily on a server, with a copy that the server can't delete | `TestBackupAndRestore`, `TestOffsiteCopy`, `TestBackupNeedsStoppedWriters`, `TestInterruptedBackup` |
| GIT-014 Monitoring | Works, alerts arrive by email, **no check from outside yet** | `TestMonitoring`, `TestAlertsArrive`, `TestProbe`, `make monitoring` for the thresholds and `make worker` for the emails. [ADR 0005](adr/0005-monitoring.md), [runbook](runbooks/alerts.md) |
| GIT-015, 020 and later | Not started | `giteond` has health and readiness only |

The contract's own README still says "proposed", because changing it would change the approved digest.

## Measured

| What | Result |
|---|---|
| Lab suite, `make lab-test` | All 25 tests passed in 816 s, none skipped. The alerts take 8 minutes of that, because they use their real delays |
| Backup of a nearly empty lab | Writes blocked for 13 s |
| Restore of it | 19 s. All 128 tables, every ref and every file identical |
| Upload lasting 70 s | Passes. With Traefik's default limit it ended at 61 s |
| Chrome 159 | 7 of 7 requests over HTTP/3 when told to require it. In ordinary visits it often chose HTTP/2 |

These are not production targets.

## Tried on the server

By hand, so nothing repeats these checks:

- From outside, no port answers, also not one that a container publishes on every address. The same ports answer
  through the private network.
- Everything runs again after a reboot, after a reboot in the middle of a backup, after a backup that was killed,
  and after a restart of the firewall.
- A backup from there was restored on another machine with another processor type. All 128 tables and every file
  were identical. The forge was nearly empty.
- The copy of that backup in the other storage could not be overwritten or deleted with the server's key, and a
  restore from there alone was identical too ([details](adr/0003-backup-format.md)).
- With Alertmanager stopped, the email about its silence came after 15 minutes, and another when it was back.

## Not verified

- Whether HTTP/3 is faster than HTTP/2. No comparison under delay or loss was run.
- Known vulnerabilities in the container images. `make audit` covers the Go code only.
- On a real server: disk speed, HTTP/3 from the internet, and a restore into service.
- A certificate from Let's Encrypt itself. The test uses Pebble, which its makers wrote for tests.
- The renewal of a certificate while the edge keeps running. The test shows it when the edge starts.
- The playbook with `giteon_open: true`. Its firewall rules and settings were tried in the lab, the whole run was not.
- An idempotency key used again for another operation. The contract forbids it; no test vector covers it.

## Missing before real data

- The docket's second copy of the backups, under separate control.
- A machine that runs `giteon-probe` from outside.
- A limit on attempts to sign in. Only the number of requests at the same time is limited.
- A review by a person of access control, transport, recovery and the contract.
