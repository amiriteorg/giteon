# Status

**2026-12-31.** The tests ran on one Mac, in the lab VM, and later in fresh Debian 13 machines. The server playbook and the email alerts were also
tried on a real Debian 13 server, first closed to the internet and then open. Nobody can register, and nothing
is visible without signing in. Other agents reviewed the access, transport and backup code twice. The first
review found 11 defects, the second 6 in the fixes. For the monitoring, and for backups that are interrupted,
the reviews found 13 and 8, and one of the server playbook and the email alerts found 9. One of the copies off
the server found 10. For the public edge, the first found 7, and a second one of the fixes found nothing that
had to change in them. One of the limit on signing in found 5. Signing in to Giteon was reviewed until nothing was
left to change: five rounds found 15, 6, 6, 2 and 0. So was noticing changes: 10, 7, 6, 5 and 3, and in the sixth
round nothing that had to change. For agents, four rounds found 12, 4, 3 and 2. All are fixed, except for what the ADRs list as limits and one sign-in that has to be
repeated in a rare case. The last fixes to the other parts have tests but no further review.
A review of the look found 14 things, and three of a repository's page found 9, 10 and 9. Three of the speed found 8, 3 and 8, two of the first in that page. All are fixed, or listed as limits in their ADR. No person has reviewed anything yet, and the [docket](docket.md) requires that for every package.

| Package | State | What proves it |
|---|---|---|
| GIT-000 Inventory, architecture | Decided | [ADR 0000](adr/0000-architecture-trust-hosting.md). The preflight playbook works on Debian 13 and Ubuntu 26.04. |
| GIT-001 Repository, CI, licenses | Done | `make check` and `make audit`, here and in the GitHub workflow. [License](adr/0004-license.md) |
| GIT-009 Contract with Hostile | **Approved by the owner for both projects** | `TestApproved`, `TestLock`, `TestSchemaVectors`, `TestStates`, `TestOpenAPI`, `TestEventSignatures`, `TestTokenClaims`, `TestReceipts`, `TestSourceSnapshot`, `TestBuildSequence`. Hostile's agent checked it with its own verifier and copied it unchanged. |
| GIT-010 Core services | Done in the lab | `TestPublishedPorts`, `TestDatabaseIsolation`, `TestSecretsStayInFiles`, `TestDataSurvivesRecreation`, `TestProjectNameIsFixed` |
| GIT-011 Edge | Done in the lab. Tried on an open server | `TestNegotiatedProtocols`, `TestBrowserUsesHTTP3`, `TestFallbackWhenUDPIsBlocked`, `TestNoEarlyData`, `TestSlowUploadIsNotCutOff`, `TestEdgeTelemetry`, `TestCertificateRenewal`, `TestPublicCertificate`, `TestLimitPerClient`, `TestContainerFirewall` |
| GIT-012 Git, access, review | Done in the lab | `TestPrivateRepositoryAccess`, `TestPasswordGuessing`, `TestProtectedBranch`, `TestRegistrationIsClosed`, `TestWebhooksCannotReachInside` |
| GIT-013 Backup and restore | Works, runs daily on a server, with a copy that the server can't delete | `TestBackupAndRestore`, `TestOffsiteCopy`, `TestBackupNeedsStoppedWriters`, `TestInterruptedBackup` |
| GIT-014 Monitoring | Works, alerts arrive by email, **no check from outside yet** | `TestMonitoring`, `TestAlertsArrive`, `TestProbe`, `make monitoring` for the thresholds and `make worker` for the emails. [ADR 0005](adr/0005-monitoring.md), [runbook](runbooks/alerts.md) |
| GIT-020 Signing in, API | Done in the lab | `TestSignInToGiteon`, `TestSignOutEverybody`, `TestGiteonsAccountIsOrdinary`, `TestRegistration`, and `cmd/giteond`: `TestAPIContract`, `TestAccessFollowsTheForge`, `TestSignInRefuses`, `TestTokensStayInside`, `TestDatabaseIsNotEnough`, `TestRefresh`, `TestSlowForge`, `TestWithdrawnConsent`, `TestNarrowConsent`, `TestSignOut`. [ADR 0006](adr/0006-sign-in.md) |
| GIT-021 Noticing changes | Done in the lab | `TestChanges`, `TestRegistration`, `TestSignOutEverybody`, `cmd/giteond/changes_test.go`, above all `TestMessages`, `TestForgeOutage`, `TestFollowAgain`, `TestLostCursor`, `TestWhoMayFollow`, `TestLookThatNeverEnds` and `TestLongTexts`, and `internal/forge`: `TestLargeAnswers`, `TestShortened`. [ADR 0007](adr/0007-changes.md) |
| GIT-040 Agents | Done in the lab | `TestAgents`, `cmd/giteond/agents_test.go` and `transfers_test.go`, above all `TestAgentPushes`, `TestLeaseEnds`, `TestNewKeyDuringALease`, `TestSignInOfAnAgentsOwner`, `TestDocumentedCommands`, `TestHeldPush`, `TestTransferEndsWithAccess`, `TestOthersOnTheSameConnection`, `TestTheAccessEndsWithTheAnswer` and `TestTransfersAtOnce`, and `internal/gateway`: `TestReadPush`, `TestRefusal`, `FuzzReadPush`. [ADR 0008](adr/0008-agents.md) |
| GIT-022 Website | **Begun**: the brand and the look of both sites, the front page, what waits for a decision, a page for each repository with its open work, its files, pictures, README files and commits, each issue and pull request, and their lists. People can comment, close and write new issues there. Search, labels, reviews of single lines and editing are still Forgejo's pages | `TestLook`, `TestRepositoryPage`, `TestWhoSeesARepositoryPage`, `TestOddThingsAreOnlyMissing`, `TestWhatIsMerged`, `TestPagesAtOnce`, `TestSignInForARepository`, `TestWaitingForADecision`, `cmd/giteond/code_test.go` and `code_odd_test.go`, above all `TestWhoSeesFiles`, `TestFiles`, `TestOddNamesOfVersions`, `TestKindsOfFiles`, `TestCommitPage`, `TestUnreadableCommits`, `TestNamesThatAreNotClear`, `TestLongNamesOnOnePage` and `TestSlowReaders`, `cmd/giteond/prose_test.go`, `pulls_test.go` and `issues_test.go`, with the real forge `TestCode`, `TestReadme`, `TestPullRequestPage` and `TestIssuePages`, and `internal/web`: `TestProse`, `TestProseSaysWhatItHides`, `TestProseLosesNothing`, `TestProseHasAnEnd`, `TestPagesKeepToThePolicy`, `TestFiles`, `TestForgeHasTheSameColours`, and `internal/tracks`: `TestLinesKeepApart`. [ADR 0009](adr/0009-look.md) |
| GIT-041 Tasks, proposals | Tasks, comparing and merging are done in the lab. **Missing:** signed evidence, and merging by a rule. Both need builds (GIT-031) | `TestTasks`, `cmd/giteond/tasks_test.go`, above all `TestTask`, `TestMergeOnlyWhatWasSeen`, `TestSomeProposalsHaveNoForm`, `TestTheForgeCatchesUp`, `TestSomeLinesAreMissing`, `TestProposing`, `TestNobodyKnowsHowItEnded`, `TestGivingMeanwhile`, `TestGivingAfterTheAgentHasLooked`, `TestGivingInTheSameMoment`, `TestTakingOver` and `TestNothingIsHidden`, with the real forge also `TestAProposalUndoesSomething`, `TestAProposalWithEverything`, `TestTheForgeIsLate`, `TestAProposalThatTakesTooLong`, `TestAProposalThatSomebodyChanges`, `TestAWriterWhoSeesNoPulls` and `TestProposingAgain`, `TestComplete` in `internal/tasks`, and `internal/compare`: `TestMeetLikeGit`, `TestMeetInNames`, `FuzzRead`. Reviewers who didn't write it got merges through that the page didn't show, hid open pull requests, and more; all of that has a test now. [ADR 0011](adr/0011-tasks.md) |
| GIT-042 Tools for agents | The way from an issue through a lease, a branch and a proposal to a person's merge is done in the lab, with tools and with the API. **Missing:** evidence that a proposal passed its checks (GIT-031), and the connection to Invincible | `TestToolsFromIssueToMerge` with the real forge, and `cmd/giteond/tools_test.go`: `TestTools`, `TestToolsRefuse`, `TestToolsThatWrite`, `TestToolsProtocol`, `TestToolsShowThatAnAgentWorks`, `TestListOfManyRepositories`, `TestToolsMatchTheDescription`; also `TestDocumentedCommands`. Reviewers who didn't write it found that the list named tasks that the agent could no longer do, and that such tasks could hide others; both have a test now. [ADR 0012](adr/0012-tools.md) |
| GIT-043 Limits, record | **Begun**: a record of what people and agents do, on the page of each issue and as a copy that anybody can check, and limits for how much an agent may do in a day and a minute. **Missing:** signed receipts, which need builds (GIT-031) | `TestTasks` and `TestAgents` with the real forge, `cmd/giteond/record_test.go`, above all `TestRecordOfATask`, `TestRecordOfPushes`, `TestPushesThatHideSomething`, `TestRecordOfAPushWithoutTheAgent`, `TestRecordOfAPushThatStops`, `TestRecordOfALongAnswer`, `TestRecordWhenTheAccessEnds`, `TestDeletionsWhenSomethingChanges`, `TestDeletionsThatWereRefused`, `TestRecordOfTwoUnclearProposals`, `TestRecordOfTitles`, `TestRecordOfASecondMerge`, `TestNothingHappensWithoutTheRecord`, `TestWhoGetsTheRecord`, `TestCopiesAtOnce` and `TestRecordOfManyAtOnce`, and `internal/record`, above all `TestCheckNotices` and `TestCheckWithoutGiteon`. For the limits `cmd/giteond/limits_test.go`: `TestChangesOfADay`, `TestChangesAtOnce`, `TestBytesOfADay`, `TestProposalsOfADay`, `TestCallsOfAMinute`. [ADR 0013](adr/0013-record.md), [ADR 0014](adr/0014-limits.md), [what the record says](record.md) |
| GIT-044 Speed with many agents | Done in the lab. Two targets of the docket are not reached: 200 ms for a page when 50 people open one without a pause, and 10 % for Git when 40 agents push at once (it is 16 %) | `make lab-load`, `TestForgeOutlivesManyPushes`, `TestAgentsLeaveRoomForPages`, `TestCodeWithoutPullRequests`, `TestLongTurns`, `TestPushesTakeTurns`, `TestTransfersWaitInLine`, `TestPullRequestsAreComparedOnce`, `TestPushesOfOthersComeBetween`, `TestLooksGoInOrder`, `TestPagesWait`, `TestConnectionsAreKept`. [ADR 0010](adr/0010-speed.md) |
| GIT-015, 023 and later | Not started | |

The contract's own README still says "proposed", because changing it would change the approved digest.

## Measured

| What | Result |
|---|---|
| Lab suite, `make lab-test` | On a fresh Debian 13 machine, 36 of 37 tests passed in 1425 s, none skipped. `TestOffsiteCopy` needs rclone 1.65 or newer for its storage, and Debian has 1.60. It passed there with a current one. The alerts take 8 minutes, because they use their real delays |
| Backup of a nearly empty lab | Writes blocked for 14 s |
| Restore of it | 19 s. All 135 tables, every ref and every file identical |
| 50 agents of one person that start at once, with 4 processors | None fails. Before GIT-044, 60 % did ([more numbers](adr/0010-speed.md)) |
| Upload lasting 70 s | Passes. With Traefik's default limit it ended at 61 s |
| Chrome 159 | 7 of 7 requests over HTTP/3 when told to require it. In ordinary visits it often chose HTTP/2 |

These are not production targets.

## Tried on the server

By hand, so nothing repeats these checks:

- Closed: from outside, no port answers, also not one that a container publishes on every address. The same ports
  answer through the private network.
- Open: of all 65,535 TCP ports, 80, 443 and the Git SSH port answer. Let's Encrypt gave a certificate for each name
  on the first try. HTTP/3, HTTP/2 and HTTP/1.1 work from the internet, and SSH takes keys only. After ten wrong
  passwords, one address was refused and another was not.
- While it was still closed, everything ran again after a reboot, after a reboot in the middle of a backup, after a backup that was killed,
  and after a restart of the firewall.
- A backup from there was restored on another machine with another processor type. All 128 tables and every file
  were identical. The forge was nearly empty.
- The copy of that backup in the other storage could not be overwritten or deleted with the server's key, and a
  restore from there alone was identical too ([details](adr/0003-backup-format.md)).
- An update from the version without signing in, after a backup: it made Giteon's account and registration by itself, and
  everything was healthy after three minutes. The owner has signed in there.
- With Alertmanager stopped, the email about its silence came after 15 minutes, and another when it was back.

## Not verified

- Whether HTTP/3 is faster than HTTP/2. No comparison under delay or loss was run.
- Known vulnerabilities in the container images. `make audit` covers the Go code only.
- On a real server: disk speed, a restore into service, a reboot while it is open, and closing it again.
- The renewal of a certificate while the edge keeps running. The test shows it when the edge starts.
- An idempotency key used again for another operation. The contract forbids it; no test vector covers it.

## Missing before real data

- The docket's second copy of the backups, under separate control.
- A machine that runs `giteon-probe` from outside.
- A review by a person of access control, transport, recovery and the contract.
