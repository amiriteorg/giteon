# Status

**2026-12-30.** Everything here ran on one Mac, in the lab VM. Nothing is deployed. Other
agents reviewed the access, transport and backup code twice. The first review found 11 defects, the second
6 in the fixes. All are fixed, and the last fixes have tests but no third review. No person has reviewed
anything yet, and the [docket](docket.md) requires that for every package.

| Package | State | What proves it |
|---|---|---|
| GIT-000 Inventory, architecture | Decided | [ADR 0000](adr/0000-architecture-trust-hosting.md). Server C does not exist yet. The preflight playbook works on Debian 13 and Ubuntu 26.04. |
| GIT-001 Repository, CI, licenses | Done locally, [license](adr/0004-license.md) chosen | `make check`, `make audit`. The GitHub workflow has never run, because there is no remote. |
| GIT-009 Contract with Hostile | **Approved by the owner for both projects** | `TestApproved`, `TestLock`, `TestSchemaVectors`, `TestStates`, `TestOpenAPI`, `TestEventSignatures`, `TestTokenClaims`, `TestReceipts`, `TestSourceSnapshot`, `TestBuildSequence`. Hostile's agent checked it with its own verifier and copied it unchanged. |
| GIT-010 Core services | Done in the lab | `TestPublishedPorts`, `TestDatabaseIsolation`, `TestSecretsStayInFiles`, `TestDataSurvivesRecreation`, `TestProjectNameIsFixed` |
| GIT-011 Edge | Done in the lab | `TestNegotiatedProtocols`, `TestBrowserUsesHTTP3`, `TestFallbackWhenUDPIsBlocked`, `TestNoEarlyData`, `TestSlowUploadIsNotCutOff`, `TestEdgeTelemetry`, `TestCertificateRenewal` |
| GIT-012 Git, access, review | Done in the lab | `TestPrivateRepositoryAccess`, `TestProtectedBranch`, `TestRegistrationIsClosed` |
| GIT-013 Backup and restore | Works in the lab, **no copy off the host** | `TestBackupAndRestore`, `TestBackupNeedsStoppedWriters` |
| GIT-014, 015, 020 and later | Not started | `giteond` has health and readiness only |

The contract's own README still says "proposed", because changing it would change the approved digest.

## Measured

| What | Result |
|---|---|
| Lab suite, `make lab-test` | All 17 tests passed in 205 s, none skipped |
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

- The copy of the backups that the server can't delete ([decided](adr/0003-backup-format.md)), a schedule, retention, and an alert when one is late.
- Monitoring and alerts (GIT-014).
- Server C, set up as [ADR 0000](adr/0000-architecture-trust-hosting.md) asks.
- A review by a person of access control, transport, recovery and the contract.
