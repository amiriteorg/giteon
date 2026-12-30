# Status

**2026-12-30.** Everything here ran on one Mac, in the lab VM. Nothing is deployed. Other
agents reviewed the access, transport and backup code twice. The first review found 11 defects, the second
6 in the fixes. For the monitoring, and for backups that are interrupted, the reviews found 13 and 8. All are
fixed, except for two that the ADR lists as limits. The last fixes have tests but no further review. No
person has reviewed anything yet, and the [docket](docket.md) requires that for every package.

| Package | State | What proves it |
|---|---|---|
| GIT-000 Inventory, architecture | Decided | [ADR 0000](adr/0000-architecture-trust-hosting.md). Nothing is installed on server C. The preflight playbook works on Debian 13 and Ubuntu 26.04. |
| GIT-001 Repository, CI, licenses | Done | `make check` and `make audit`, here and in the GitHub workflow. [License](adr/0004-license.md) |
| GIT-009 Contract with Hostile | **Approved by the owner for both projects** | `TestApproved`, `TestLock`, `TestSchemaVectors`, `TestStates`, `TestOpenAPI`, `TestEventSignatures`, `TestTokenClaims`, `TestReceipts`, `TestSourceSnapshot`, `TestBuildSequence`. Hostile's agent checked it with its own verifier and copied it unchanged. |
| GIT-010 Core services | Done in the lab | `TestPublishedPorts`, `TestDatabaseIsolation`, `TestSecretsStayInFiles`, `TestDataSurvivesRecreation`, `TestProjectNameIsFixed` |
| GIT-011 Edge | Done in the lab | `TestNegotiatedProtocols`, `TestBrowserUsesHTTP3`, `TestFallbackWhenUDPIsBlocked`, `TestNoEarlyData`, `TestSlowUploadIsNotCutOff`, `TestEdgeTelemetry`, `TestCertificateRenewal` |
| GIT-012 Git, access, review | Done in the lab | `TestPrivateRepositoryAccess`, `TestProtectedBranch`, `TestRegistrationIsClosed`, `TestWebhooksCannotReachInside` |
| GIT-013 Backup and restore | Works in the lab, **no copy off the host** | `TestBackupAndRestore`, `TestBackupNeedsStoppedWriters`, `TestInterruptedBackup` |
| GIT-014 Monitoring | Works in the lab, **alerts have no destination yet** | `TestMonitoring`, `TestAlertsArrive`, `TestProbe`, and `make monitoring` for the thresholds. [ADR 0005](adr/0005-monitoring.md), [runbook](runbooks/alerts.md) |
| GIT-015, 020 and later | Not started | `giteond` has health and readiness only |

The contract's own README still says "proposed", because changing it would change the approved digest.

## Measured

| What | Result |
|---|---|
| Lab suite, `make lab-test` | All 21 tests passed in 822 s, none skipped. The alerts take 8 minutes of that, because they use their real delays |
| Backup of a nearly empty lab | Writes blocked for 13 s |
| Restore of it | 19 s. All 128 tables, every ref and every file identical |
| Upload lasting 70 s | Passes. With Traefik's default limit it ended at 61 s |
| Chrome 159 | 7 of 7 requests over HTTP/3 when told to require it. In ordinary visits it often chose HTTP/2 |

These are not production targets. There is no backup schedule, so there is no recovery point to state.

## Not verified

- Whether HTTP/3 is faster than HTTP/2. No comparison under delay or loss was run.
- Known vulnerabilities in the container images. `make audit` covers the Go code only.
- On a real server: anything but the preflight. That leaves the firewall, disk speed, UDP from outside and
  a restore onto another machine.
- An idempotency key used again for another operation. The contract forbids it; no test vector covers it.

## Missing before real data

- The copy of the backups that the server can't delete ([decided](adr/0003-backup-format.md)), a schedule and retention.
- An address that receives the alerts, a heartbeat service, and a machine that runs `giteon-probe`.
- Server C, set up as [ADR 0000](adr/0000-architecture-trust-hosting.md) asks.
- A review by a person of access control, transport, recovery and the contract.
