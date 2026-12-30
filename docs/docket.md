# GITEON
## Implementation docket — QUIC-first federated software infrastructure

**Revision:** 1.1 (GHIC-1 interconnectivity) | **Date:** 2026-12-30 | **Status:** proposed greenfield engineering plan  
**Audience:** DOOMERIUS, Giteon maintainers, implementation agents, infrastructure operators  
**Authority:** This docket authorizes planning and implementation in a development environment only. It does not authorize purchasing resources, deploying to production, changing DNS, migrating live repositories, or exposing public compute.

---

## 0. Executive decision record

Giteon is a Git-compatible, agent-native software forge and eventually an interoperable network of independently operated forges. It is not a new VCS, a central social network with mirrors, or a compute marketplace. Ship a reliable forge fast, then build machine collaboration and genuine federation.

- **Launch foundation:** Forgejo, unmodified wherever possible; PostgreSQL; ordinary Git via HTTPS/SSH. Giteon's original React/TypeScript UI and Go control plane use the forge's supported interfaces. Preserve the upstream fallback UI for capabilities not yet replaced.
- **Transport:** public HTTP/3 over IETF QUIC from the first deployment; HTTP/2 and HTTP/1.1 remain supported. Native Git and SSH remain compatible. Optional native QUIC replication is a later protocol experiment, not a launch dependency.
- **Topology:** production node A, physically separate compute node B; offsite private storage; independent federation peer and probe when approved. No transparent multi-master Git or two-node automatic failover.
- **Security:** no anonymous job execution at alpha, no shared admin PAT for agents, no privileged CI on production, no replayable writes via 0-RTT, no cross-node private data by default. Allowlist federation peers initially.
- **Performance:** establish a reproducible baseline and budgets; optimize Git pack streaming, authorization-aware caches, connection reuse, indexing, compression and disk utilization before inventing protocols.
- **Ownership:** Giteon hosts source/collaborates/distributes; Hostile is the primary application hosting, isolated execution and deployment provider; Genos owns alternative version-control semantics; Invincible executes agent engineering; OpenClone is pilot tenant; Apostate Research develops experiments. Each must work independently. Giteon Foundry owns workflow policy and delegates physical compute to Hostile rather than duplicating Fleet. GHIC-1 below governs the interface.

### Known facts and assumptions

User-described hardware: two Ryzen 9950X machines (128 GB and 196 GB RAM, 2 TB NVMe each); Mac mini M5 Pro 48 GB, MacBook Pro M3 Pro 36 GB, RTX 5070 Ti laptop 32 GB. Existing Coolify is remembered but its actual topology and host provider are unverified. Network throughput, port access, public IP, hardware virtualization, disk redundancy, available space, domain ownership and billing have not been verified. GitHub search for Giteon in `amiriteorg` found no accessible match; this is not proof no repository exists. No server, DNS or repository was changed.

Use proposed `giteon.dev` (product), `giteon.org` (project/governance), and optional `giteon.sh` (CLI) only after confirming ownership. Replace any domain that has not been acquired. Use a disposable separate lab domain for experimental federation, not the canonical identity domain.

### Definition of success

A user can import a permitted repository, clone it with normal Git, open/review/merge a branch under policy, launch a trusted isolated build, examine artifacts, and export the project. An agent can receive a scoped task lease, propose a patch, attach signed evidence and expire its access. A second independent operator can ultimately accept a public contribution across nodes without relying on a Giteon-operated directory. Demonstrate restore and failure behavior before public availability.

---

## Joint interconnectivity contract — GHIC-1 (normative for both projects)

**Contract:** Giteon–Hostile Integration Contract (GHIC) v1alpha1, revision 2026-12-30. This exact section is carried in both implementation dockets at revision 1.1. It supersedes any conflicting standalone assumptions about compute scheduling, production ingress, shared capacities, release promotion and cross-project milestones. It specifies proposed interfaces, not existing implementations. Neither project requires the other to boot or operate independently. The integration is opt-in and disabled until explicitly configured. Invincible and Genos remain optional.

### GHIC-1.1 — Ownership and independent boundaries

| Resource or decision | Sole authority | Other platform's responsibility |
|---|---|---|
| Source repository, refs, Git access, PR, branch rules, task acceptance | Giteon (Forgejo for Git/ACL) | Hostile fetches authorized source; never writes repository metadata or merges |
| CI workflow/run definition, check status, merge gate | Giteon Foundry/Forgejo | Hostile executes a bounded job and returns evidence; cannot declare a merge approved |
| VM, build job, runtime, node lease, pool placement, quotas | Hostile | Giteon requests execution; displays status and cancels authorized runs |
| Deployed artifact, OCI digest/attestation, preview and release | Hostile | Giteon links/verifies receipt and displays deployment status against commit |
| Production environment, runtime secrets, domains, promotion/rollback | Hostile | A protected Giteon branch may request a deployment candidate, never bypass deployment approval |
| Agent identity, task and repository scope | Giteon/Invincible for task identity; Hostile for compute principal | Independently authorize and intersect both grants; no automatic role inheritance |
| Git, LFS, source packages, issues, Giteon DB | Giteon | Hostile provisions durable volumes and invokes app-specific backup hooks |
| Hostile database, runtime registry/cache, nodes, backup catalog | Hostile | Never hosted solely in Giteon's internal registry or database |
| Federation identity and external repo/PR/mirrors | Giteon Fabric | Hostile supplies isolated capacity when authorized locally, never trusts remote events as build commands |

**No duplicate scheduler:** Giteon Foundry is the logical workflow/run coordinator and execution-provider interface; Hostile Fleet is the sole scheduler for Hostile-enrolled resources. For native Forgejo Actions compatibility, Forgejo assigns jobs to its own eligible runner(s); Hostile allocates, limits and cleans up the dedicated runner VM pool, without separately scheduling the same workflow through the direct build API. Pilot mode uses approved first-party repo-scoped runners in isolated VMs, with no public or fork secrets. Do not promise per-job runner registration if the selected Forgejo version cannot enforce it. For Hostile OCI application builds/verification, use the direct GHIC API. Select exactly one execution mode per workflow purpose. Giteon's standalone adapter can use separately administered Forgejo runners when Hostile is absent; such nodes must not be jointly claimed by both schedulers.

### GHIC-1.2 — Pairing, identity and least privilege

An operator on each side creates a connection and explicitly maps a Giteon instance/repository UUID to one Hostile tenant/project and named environments. Record both installation IDs, canonical base URLs, TLS trust/key fingerprints, approved source origin, allowed job profiles, budgets, branch/environment mapping, scopes and enabled features. Stable UUIDs, not repo names or URLs alone, identify resources. Renames can update display URLs without transferring grants. Reject unmapped repo/project pairs and default-deny all actions. Pairing/revocation require authorized operators; one node's federation identity is never a Hostile admission credential.

Use separate service identities per connection, mutually authenticated TLS or TLS with audience-bound short-lived service JWT/OAuth client credentials using established libraries; verify configured issuer, subject, audience, expiry, key validity and local status. Node mTLS, Git SSH, agent task, signing and federation keys are distinct. Credential rotation accepts explicitly configured old/new keys only during bounded overlap. The initial paired service principal may request builds, previews, read status/logs and cancel its own work, not create nodes, read secrets, approve production, change domain or merge. User sessions and roles remain independent; optional common external OIDC later, never a shared session cookie or mandatory login service.

**Source grant:** Giteon verifies repository ACL, exact immutable commit, workflow origin, task/actor, requested target and trust classification. It issues a short-lived opaque, audience-bound grant reference scoped to the connection, repo and execution intent. Hostile exchanges it through the authenticated source-grant endpoint after admission. The response is a bounded authorized source snapshot with verified manifest OR a repo-specific temporary read-only Git credential; a Git credential may allow reading the whole repo and is not falsely described as commit-only access. Allow that mode only when caller is authorized for the whole repo. Hostile always checks out/verifies exact OID/object format. Never include a token in URL, event body, logs, image or cache; store only reference/fingerprint; redeem idempotently for the same accepted build/lease within expiry (or rotate/reissue via ACL recheck). Explicitly handle LFS and submodules with separate authorized/digest-verified grants; no accidental recursive credentials. If exact source scope cannot be safely enforced, defer or reject private builds. Revocation stops new fetches/actions, cancels in-flight jobs on best effort via bounded leases and prevents later promotion; cannot erase already fetched bytes instantaneously. Never send live production credentials to a build/preview.

### GHIC-1.3 — Versioned interface and wire contracts

Use existing API roots (Hostile `/v1`, Giteon `/api/v1`). Default H3 when client/edge demonstrably support it, H2 fallback; normal Git HTTPS/SSH remains independent. NO 0-RTT for authenticated integration operations. JSON OpenAPI schema + JSON Schema vectors; prefix incompatible changes with new major contract; additive changes negotiated, unknown major or mandatory feature rejected. Both repositories eventually generate typed clients from one reviewed canonical public specification (proposed neutral protocol directory `protocol/ghic/v1alpha1/` in a separately mirrored source tree, independent of Giteon availability). During bootstrap commit identical frozen schema/vectors in both repositories and verify SHA-256 lockfile; no runtime remote code/spec fetch. Proposals here sufficient for scaffolding, not a fully implemented schema.

| Consumer → service | Method/path | Required behavior |
|---|---|---|
| Both directions | GET /v1/integration/capabilities (Hostile); GET /api/v1/integration/capabilities (Giteon) | authenticated after connection bootstrap; versions, install id, max request sizes, supported profiles/features and evidence algorithms |
| Giteon → Hostile | POST /v1/builds | admit mapped immutable source/application build; 202 with build id, status URL, generation; not synchronous execution |
| Giteon → Hostile | GET /v1/builds/{id}; POST /v1/builds/{id}/cancel | authoritative polling or cancel own request (cancel asynchronous); no duplicate execution |
| Giteon → Hostile | POST /v1/previews; GET /v1/previews/{id} | preview from approved build/artifact, unique private origin and TTL, authorization on access and renewal |
| Giteon → Hostile | GET /v1/releases/{id}; POST /v1/deployments; GET /v1/deployments/{id} | request staged deployment, read status; production promotion stays a separate privileged Hostile operation |
| Authorized Hostile operator → Hostile | POST /v1/deployments/{id}/promote or /rollback | explicit plan, expected generation, environment approval and audit; Giteon paired service not granted this scope |
| Giteon/authorized agent → Hostile | POST /v1/sandboxes; GET /v1/sandboxes/{id}; POST /v1/sandboxes/{id}/destroy | scoped dev VM/capacity reservation, task-lease binding, bounded TTL; optional feature after MVP; exec/port routes separately scoped |
| Hostile → Giteon | POST /api/v1/integrations/hostile/connections/{id}/source-grants/{grant_id}/redeem | auth and latest ACL check, exact accepted intent, temporary source access as above |
| Hostile → Giteon | POST /api/v1/integrations/hostile/connections/{id}/events | signed bounded status event, durable inbox + dedup; 2xx after commit, never triggers automatic merge |
| Giteon → Hostile | GET /v1/builds/{id}/events; GET /v1/deployments/{id}/events | authorized cursor stream; polling fallback, redact log data; previews remain private |

Capabilities, build, preview, deployment and source-grant endpoints above are implementation requirements, not a claim they exist. A connection is mapped to exactly one peer; configure base URLs to avoid arbitrary remote fetches. UUID formats, max sizes, rate limits and error schemas locked in joint fixtures. Return 401 for invalid auth, 403 for denied scope (avoid disclosing private resource existence), 409 stale generation/same key different payload, 422 invalid input, 429/503 retry with bounded backoff. Do not put secret material or unrestricted remote links into errors. All cross-platform mutations have principal-scoped idempotency key and request body hash. Same key + same input returns existing id/result, same key + changed input conflicts. Persist mapping before reporting accepted; if request times out, reconcile using key/ID without blindly creating another job.

Example direct application-build intent (illustrative IDs/digests; validated schemas must enforce exact lengths/formats; grant ref is not a bearer credential):

```json
{
  "contract": "ghic/v1alpha1",
  "connection_id": "connection-id",
  "request_id": "globally-unique-intent-id",
  "giteon": {
    "instance_id": "forge-instance-id",
    "repo_id": "stable-repository-id",
    "workflow_run_id": "logical-run-id",
    "task_id": null,
    "proposal_id": "optional-proposal-id",
    "source": {"object_format": "sha1", "oid": "<40 lowercase hex chars>"},
    "grant_ref": "opaque-grant-reference"
  },
  "hostile": {
    "project_id": "mapped-project-id",
    "environment": "preview",
    "profile": "oci-linux-amd64",
    "recipe_digest": "sha256:<64 hex chars>",
    "policy_revision": "allowed-profile-revision"
  },
  "limits": {"cpu": 4, "memory_mib": 8192, "timeout_seconds": 1800}
}
```

Local side independently derives trust class (fork, approved branch, operator-system), policy, quotas and credential scopes; caller cannot elevate by modifying fields. Request carries correlation, not authority to execute arbitrary shell or choose privileged manifests. Bounds may be lowered or request rejected. Persist Hostile job/lease ID separately from Giteon workflow/task lease ID. Device/login tokens are never reused for inter-service calls.

### GHIC-1.4 — States, event receipts and recovery

Build state: requested/admitted → queued → running → verifying → succeeded/failed/cancelled/expired. Cancel-requested is intermediate; never label a terminal build succeeded without evidence. Preview: pending → healthy/unhealthy → expired/deleted. Deployment: candidate → verifying → approval_required → deploying → active/failed/rolled_back. Hostile owns transitions and revision; Giteon derives check state, not runtime state. A build may succeed while deployment fails; show them separately. A remote/unreachable status is unknown, never success. Use a monotonic revision per aggregate and explicit immutable attempt IDs; retries get new attempts, not mutated terminal evidence.

Event envelope: `contract, event_id, connection_id, issuer_instance_id, occurred_at, resource_type, resource_id, revision, request_id, workflow_run_id, repo_id, state, receipt_ref, payload_digest`; signed authenticated callback with bounded timestamp, event ID and body integrity (standard HTTP signing scheme or reviewed per-connection HMAC over raw bytes and timestamp). Exact sign/verify algorithms and vectors defined in schemas; do not invent crypto. Retries reuse event_id and payload, freshly signed delivery timestamp. Receiver validates route connection, issuer, request mapping, repo scope, key, time, size and digest; duplicate same digest no-op, conflicting payload rejected/audited. Out-of-order older revision ignored after record; gaps reconcile with authoritative GET; DLQ + operator replay, not infinite retries. Persist durable outbox on producer and inbox on consumer. Reconcile checks/runs after restarts, connection outage, queue drain and restore; periodic polling uses bounded concurrency and jitter. Authz rechecked on status/log/artifact retrieval; signed URLs short expiry, never publicly embed privileged URLs. No raw secrets or unbounded logs in events. Cross-service atomic commit is not assumed.

Evidence receipt: signed immutable statement binding issuer and key ID, execution attempt and connection IDs, source instance/repo/object format/exact OID, actual checkout/source-manifest digest, workflow/recipe and dependency-lock digests, policy revision, execution/profile/trust class, tests/result and verification artifact digests, OCI image digest if any, relevant build-time configuration digest (secret references/versions only, never values), timestamps and resource usage. Hostile trusted signing component—not untrusted guest—attests observed result. Use standard signing library, reviewed format, local trust roots and key rotation; validate signature and subject against expected run/OID/recipe/environment before Giteon records verified check. An attestation is evidence of an assertion, not proof of bug-free software. Required independent tests/review still apply. GitHub/other external-origin credentials not shared across connections. Registry bytes stay with owner; links/receipts are portable and exportable without forcing Hostile registry to be Giteon's package registry.

### GHIC-1.5 — Concrete end-to-end flows and failure behavior

1. **Pull request:** Giteon resolves exact head/base and approved workflow definition, checks trust/permissions and creates logical run. Foundry sends idempotent build intent; Hostile accepts mapped job, redeems grant, executes in B VM, publishes digest and signed evidence; Giteon checks signature/identity/expected commit and shows check plus private preview link. Preview access requires current Hostile permission and explicit mapping/re-evaluation; no bearer URL or Giteon session cookie forwarded. Agent receives only its own scoped logs. Forks are disabled in alpha, later no secrets/cache poisoning. External federated contributor triggers no executable code without local explicit approval.
2. **Merge and deploy:** Giteon is sole merge authority; branch protections verify exact commit and expected workflow. A new merged commit or changed build inputs invalidates old build evidence for promotion; rebuild/reverify actual commit. An allowlisted protected branch may request a staged deployment from same verified artifact if input/config compatible. Giteon sends candidate intent; Hostile independently verifies digest, policy, environment and authorized human approval (or later explicitly reviewed constrained policy). Hostile routes healthy release; sends active/failed/rolled_back status. No PR merge is contingent on live Hostile access unless a required check policy explicitly marks it blocked; failed deploy never reverts Git automatically. No production rollback silently restores a database.
3. **Agent:** Giteon task lease authorizes repo operations; Hostile allocates resource lease and checks mapping, expiry and resource limits; Invincible runs in disposable sandbox with scoped checkout. Agent submits proposal to Giteon; build is fresh checkout, never arbitrary mutated guest disk. Revocation/cancellation traverses both leases; bounded expiry preserves safety during outage. No automatic retry of non-idempotent external effect.
4. **Giteon unavailable:** Hostile retains approved active deployments and runs independent Git/OCI projects; current source job that has not fetched cannot fabricate source, retries bounded/blocked. Retry delivery on recovery; no lockup or required Giteon OIDC/registry/bootstrap. Restore Giteon from verified external image + volume/config/DB/object backup generation.
5. **Hostile unavailable:** Giteon Git/PR/issue and standard export remain usable if runtime host/edge healthy (controller loss alone does not stop app). Build/deploy checks become queued/unknown, required gates blocked. If physical A or shared edge fails both can be down; not HA. Standalone Giteon recovery on trusted independent host with portable manifests, documented identity migration, source backup. Optional standalone runner adapter configured only after stopping original attempts/fencing provider; never authorize two execution owners for same attempt.
6. **Cross-restore:** independent DB roles, persistent data and recovery manifests, shared PG instance allowed only with logical isolation and tested selective/coherent restoration (or dedicated DB if budget permits). No wholesale PG PITR over unrelated app without approved recovery plan. Compare mapping/attempt IDs and aggregate revisions after restore, reconcile, mark ambiguous states unknown, cancel expired leases, rotate enrollment/service keys as needed; no replay of a historic deploy/merge. Keep bootstrap keys, installers, signed image copies, backup catalog and routing configs outside both systems. Edge retains last valid routes if Hostile controller offline. Fail closed on new promotions.

### GHIC-1.6 — Shared hardware, release sequence and joint task gates

Canonical single-operator topology: A (9950X/128 GB, 2 TB) trusted runtime, Hostile bootstrap/control/edge + separated Giteon/Forgejo/Hostile logical DB/roles; start shared PG budget 24–32GB, Giteon services 20–28GB, search 8–12GB, Hostile control/web/observability 8–12GB, OS 10–16GB with remaining cache/headroom (planning estimates; actual sizing measured). B (9950X/196 GB, 2 TB) **Hostile only** placement for VM/build/CI/sandboxes and separate synthetic lab; reserve 24GB+ host and start 4 x 4 vCPU/16GB guests, raise only after benchmark. Mac mini signed/Apple and Zephyrus GPU trusted workloads later; MBP admin. Never expose B publicly or use it for production DB backups. Public compute requires dedicated host + security review. One edge per public IP, HTTP80, TCP/UDP443, dedicated Git SSH2222 or dedicated IP22; admin and DB internal. Separate Giteon package registry and Hostile OCI registry; preview origin on separate registrable domain; verify domain ownership. One shared disk quota/monitoring budget, not additive allocations: cap Git initially ~0.7–0.9 TiB only if actual disk supports it; reserve >=20% free for pack/DB maintenance, allow ~200–300 GiB DB/index/log and ~100–150 GiB Hostile local images/registry, rest host/temp; move artifacts to approved object storage, reject ingest at 80%. Shared PG and same A are shared failure domains, not redundancy. Backup target daily coherent RPO ≤24h and RTO ≤4h **after drills**, not guarantees.

Joint delivery gate (relative to approved kickoff, estimates; any gate may delay launch):

| Joint milestone | Giteon work | Hostile work | Gate |
|---|---|---|---|
| J0 days 1–3 | GIT-000/001/009 | HST-000/001/009 | Shared ADR/spec/vectors and inventories; independent bootstrap and trust boundary |
| J1 weeks 1–2 | GIT-010–015/020, standalone Forgejo lab | HST-010–012/020–023/030–032, trusted runtime/build | Both boot without other; H3/TCP/Git tested; restore drills and isolated synthetic job |
| J2 weeks 3–5 | GIT-021–024/029–031/034 | HST-034/040/043 | Two independently implemented GHIC ends; direct build + evidence + private preview + candidate/rollback, standalone fallback and outage suite |
| J3 weeks 5–8 | GIT-035, authorized OpenClone pilot | HST-050/051 | Giteon system project deploy **after J2 AND coherent restore**; independent recovery images, verified source/Git/LFS; explicit rollout approval. Coolify untouched until separate migration |
| J4 months 2–3 | GIT-040–043 | HST-041/042 | Full scoped agent task/compute lease, proposal and verified release request; independent merge and production approval |
| J5 months 4–6+ | GIT-050–055 | HST-060/061/070 as ready | Giteon federation lab on disposable domain; optional distributed Hostile nodes; no dependency between federation protocols |
| Later separate approval | GIT-070 | HST-080 | Qualified review + dedicated public compute; no open registration/compute implied |

Acceptance suite shared between repos: common OpenAPI/JSON schemas + valid/invalid vectors; mocked contract tests independent of other repo; pinned partner image test in disposable lab. Cases: create duplicate/replay and changed body; mismapped repo/project/wrong audience/revoked issuer, source OID changed or access revoked, forged receipt/wrong image or workflow digest/stale attempt, fork gets no secret, user tries direct promote or merge from paired principal, expired preview/privacy and cross-tenant logs, dropped/out-of-order callbacks and dedup, node disconnect/cancel, H3 real negotiation and UDP-blocked fallback, independent bootstrap, both outage directions and restore/reconcile, stateful migration/rollback limitation, source export and OCI export outside originating service. Test observed behavior and retain sanitized evidence; no fake check success or skipping negative tests. Integration version change requires dual compatibility run, both maintainers approve contract and hashes, old peer remains functional or receives explicit unsupported-feature error. No public release if joint gates fail.

### GHIC-1.7 — Shared operator handoff

The two dockets' project-specific tasks are complementary; implement GHIC from one locked copy and update the duplicate specification in both if changed. Owner approvals: verify domains, node/network access, deployment mode (independent Compose/Ansible bootstrap, optional existing Coolify bridge), paid storage/VPS, repository mapping and production promotion policies. No code generated by agents is assumed production ready unless tests pass and authorized operator approves. No live changes, billing, DNS, access or migration are authorized by this planning document.

---

## 1. Product scope and priority

| Component | Purpose | First release |
|---|---|---|
| Forge | Users, orgs, repositories, Git, issues, PRs, reviews, releases, permissions | Alpha |
| Foundry | Logical CI workflow coordination, execution-provider adapter, verified checks/logs/artifact links; Hostile owns compute placement | Alpha |
| Agent Gateway | Machine principals, scoped task leases, proposals, evidence | Private beta |
| Registry | LFS, packages, OCI where verified supported | Alpha/β |
| Vault | Export, recovery and signed public mirrors | Alpha backups; beta mirrors |
| Fabric | Federated actor discovery and collaboration | Experimental beta |
| Atlas | Federated public repository indexing | Later |
| Genos Adapter | Alternative VCS backend | Later, contract first |

Phase 1 UI surfaces: home/repository list; tree/blob/diff/commit browser; issues; PR conversation/files/checks; actions; releases; organization settings. Use a visually original Giteon design, accessible keyboard navigation, responsive layouts, dense but legible code, dark/light modes, bookmarks and clear status/error states. No cosmetic fake functionality, proprietary UI clone, billing or custom social feed in alpha. Large diffs virtualized, binary files and pathological text safely rendered with limits. Native Forgejo fallback is access-controlled and honors the same ACLs.

---

## 2. Stack and decision gates

| Layer | Decision | Qualification |
|---|---|---|
| Forge | Forgejo supported release, OCI image | On 2026-12-30, stable 17.0.5 and LTS 15.0.15 listed; stable support ends Jan 28 2027, LTS July 15 2027. Recheck at build; use tested patched supported branch; later agent integration may require newer supported stable. [S1] |
| Backend | Go, standard net/http or chi, OpenAPI; pgx/sqlc | Modular monolith plus worker mode |
| Frontend | TypeScript, React, Next.js SSR | System fonts or licensed chosen typography; optimize hydration; no unbounded client fetching |
| Database | PostgreSQL, separate logical databases/roles for forge and Giteon | Choose supported major after Forgejo compatibility check; 17/18 candidates; pin patch and backups |
| Repository files | Native Git with local filesystem on NVMe | Never mount S3 as bare Git filesystem |
| Bulk objects | S3-compatible private buckets for LFS, attachments, packages, logs/artifacts | Validate storage features against selected Forgejo version [S4] |
| Jobs | Postgres transaction outbox, lease-based worker using SKIP LOCKED | No Redis/Kafka/NATS until benchmark justifies |
| Search | Native search + PostgreSQL FTS; Zoekt later | Authorization at retrieval time, isolation for private index |
| Edge | Traefik v3 supported release, HTTP/1.1/2/3 | Hostile Edge for main instance; standalone Traefik or Coolify lab bridge. Single edge owner per IP |
| CI | Forgejo Runner + Hostile VM provider / GHIC direct OCI build adapter | Forgejo schedules native runner workflows; Hostile schedules physical VM/build placement; standalone runner fallback [S5] |
| Isolation | KVM/QEMU disposable Linux VMs; Firecracker evaluation | Verify /dev/kvm; stronger controls for hostile public workloads [S12] |
| Networking | WireGuard for management; TLS service APIs | Separate trust zones; SSH only exposed for Git where required |
| Federation | ForgeFed/ActivityPub, versioned documented Giteon extensions | Research/upstream first; no false compatibility claim [S7,S8] |
| Native QUIC | quic-go, HTTP/3; peer transport adapter experiment | Audited maintained library, no homegrown crypto or congestion control |
| CLI | Native Go binary | HTTPS API client, headless/scoped auth with standard Git interoperability |
| Provisioning | Hostile system project + independent Ansible/Docker Compose fallback | Portable Giteon manifest and persistent volumes; no circular bootstrap, no second ingress proxy |
| Observability | OpenTelemetry, Prometheus, Grafana; structured logs | Keep labels bounded; redact secrets; private dashboard |
| Supply chain | Locked images by digest, SBOM, artifact signatures, dependency scans | Build externally, sign, verify before promotion |

Forgejo ACLs and repositories remain authoritative. Do not write its DB directly. Webhooks are at-least-once; reconcilers poll authoritative API and repair gaps. Store Giteon data in a separate database. A cross-service workflow is not atomically committed; model pending/accepted/failed states, idempotency keys and reconciliation. Use upstream features before maintaining a fork. Review licensing before redistributing and publish required corresponding source for redistributed modified GPL components; licensing review and an ADR are required. Separate service licensing proposed AGPLv3; CLI/SDK and protocol spec permissive, subject to founder/legal review.

### Data model (Giteon-owned)

- `principals(id, kind, forge_subject, disabled_at)`, `agents`, `agent_keys`, `repo_bindings`.
- `tasks` (state, repo, target ref, immutable base OID, acceptance criteria), `leases` (agent, scope, expires, revocation), `proposals` (source ref/OID, base, state).
- `receipts` (issuer, run, task, commit hash/object format, workflow/source digest, result/artifact digest, resource use, signature, redacted summary). No hidden reasoning or raw model trace required; minimize sensitive logs.
- `outbox`, `webhook_inbox` (unique provider delivery id / content hash), logical `workflow_runs`, `provider_bindings`, `execution_attempts` (Hostile job/lease IDs separate), `source_grants`, retry and dead-letter state.
- Later: `actors` (canonical HTTPS URI, local stable ID, signing keys), `peers`, `remote_objects`, `federation_inbox`, `delivery_attempts`, `replica_manifests`, `blocked_actors`.
- RBAC decisions always consult current authoritative permissions for repo access. Never infer access from visibility of a cached result. Every mutation audited. Secrets stored outside business tables.

### API sketch

Versioned OpenAPI; user sessions via secure HTTP-only, same-origin cookies + CSRF protection; machine requests via short-lived audience-bound credentials. Use request IDs, RFC-compatible status codes, cursors, retry budgets and consistent error envelopes. Do not make private contents appear in errors.

| Method | Path | Semantics |
|---|---|---|
| GET | /api/v1/repos | authorized repository listing |
| GET | /api/v1/repos/{id}/tree?ref=... | authorized tree at resolved ref |
| POST | /api/v1/tasks | create objective, validate policy and base OID |
| POST | /api/v1/tasks/{id}/leases | scheduler assigns scoped machine principal |
| POST | /api/v1/tasks/{id}/proposals | idempotent proposal bound to exact base/head |
| POST | /api/v1/receipts | signed result, digest validation, strict size |
| POST | /api/v1/integrations/hostile/connections/{id}/events | durable mapped Hostile event delivery (GHIC-1) |
| POST | /api/v1/integrations/hostile/connections/{id}/source-grants/{grant_id}/redeem | scoped temporary source access (GHIC-1) |
| POST | /api/v1/proposals/{id}/merge | enforce forge rules + human/authorized policy; never implicit auto-merge |
| GET | /api/v1/runs/{id}/events | bounded SSE log stream; reconnect cursor |
| POST | /internal/webhooks/forge | verified signature and replay/delivery protection |
| POST | /federation/inbox | later allowlisted, signed, bounded activities |

SSE/API responses are streamed; cancellation frees backend resources. Avoid exposing Forgejo admin credentials to browser. Use per-user or scoped integration auth where supported. Validate availability of Authorized Integrations on chosen release [S6]; if absent, use individually scoped, rotated credentials for private alpha only or defer the feature. Task leases must not promise a scope stronger than actual forge rights. Revoke underlying credentials when appropriate; check lease on each gateway action; no bypass via direct Git endpoints.

---

## 3. QUIC-first transport architecture (mandatory)

### 3.1 Transport layering

```
Browser / agent CLI
  |- UDP :443, HTTP/3 (TLS 1.3 within QUIC) --> Edge
  |- TCP :443, HTTP/2 or HTTP/1.1 TLS -------> Edge
  '- standard Git SSH :2222 (or dedicated IP :22) -> Forge SSH
                                          |
                         private HTTP/TLS or Unix socket
                                          |
                   Giteon API/UI --> Forgejo --> PostgreSQL/NVMe
                                          |
                               artifact object store

 Independent node <--> signed HTTPS federation messages
                   H3 when mutually supported, H2 fallback
 Optional native peer data plane (later, separate port/ALPN)
```

QUIC eliminates TCP connection-wide blocking between independent streams under loss, permits connection reuse and may improve handshake/roaming behavior. It does not remove packet loss, congestion, CPU overhead, bandwidth limits, Git pack generation or slow storage. The reverse proxy terminates H3; upstream HTTP/TLS is an independent transport. Do not label internal traffic end-to-end QUIC if it is not. QUIC runs on UDP and HTTP/3 uses TLS 1.3 [S9,S10]. Preserve standard Git HTTP/SSH; Git's documented http.version options are HTTP/2 and HTTP/1.1, so do not make H3 a Git CLI dependency [S11].

**Edge config intent** (illustrative, verify installed Traefik/Coolify syntax, not a complete deployment):
```yaml
entryPoints:
  web:
    address: ":80"
  websecure:
    address: ":443"
    http3:
      advertisedPort: 443
```
Map both 443/tcp and 443/udp on the existing single proxy. TLS routers only. Redirect HTTP to HTTPS except certificate challenge path as needed. Ensure host firewall and hosting-provider ACL support UDP. Set Alt-Svc through the proxy as appropriate; verify negotiated h3 instead of trusting a response header. If Cloudflare proxy is used, determine where H3 terminates and separately test the origin; do not assume passthrough QUIC, request-size limits or origin capabilities. Start origin direct on dedicated test subdomain and compare.

TLS: modern supported cipher/config; TLS 1.3 for H3; TLS 1.2/1.3 on TCP only if interoperability warrants. Enforce certificate validation; ACME renewal alert. Do not disable SSH host-key or TLS certificate verification. HSTS after confirming domain and recovery configuration (avoid global preload initially). Set trusted forwarded-address ranges; don't accept spoofed headers. No admin panel or DB advertised publicly.

### 3.2 QUIC security and reliability

- **Disable TLS/QUIC 0-RTT early-data acceptance initially**, including at intermediary edges; if terminator cannot demonstrate safe handling, reject early data at the terminating boundary or do not expose mutable endpoints there. Test replay behavior using resumed sessions. No early-data pushes, merges, token minting, leases, webhooks, private reads, billing or federation changes. Future explicitly safe public cache reads only after reviewed replay model; RFC 9114 requires anti-replay handling [S9].
- Bound handshake rate and time, unauthenticated connections, streams per connection, header/body size, receive windows, idle timeout, per-principal throughput and storage quotas. Rely on standards-based address validation/anti-amplification and congestion control. Tune from measurements; do not disable safeguards to increase benchmarks. Monitor saturation, DoS and retry counters.
- Authenticate each application operation; IP changes cannot grant new authorization. Prevent session fixation and request replay. Every non-idempotent job/merge uses idempotency key and recorded result; conflicting payload under same key = error.
- Keep TCP fallbacks. Test UDP block, packet loss, MTU/path changes, reconnect, certificate renewal and old clients. Avoid indiscriminate retries of mutations; retry only with idempotent operation semantics.
- Do not use an unbounded WebTransport or custom datagram layer for core forge. SSE/ordinary streaming HTTP is enough at first. Reliable streams for metadata, artifacts and Git objects; no unreliable datagrams for integrity-critical state.
- Security updates: subscribe to Traefik, Go/quic-go, Forgejo and OS advisories; release checks and automated alerts; patch critical exploitable issues promptly after canary.

### 3.3 Native transport milestone (not an MVP rewrite)

Prototype `giteon sync` over authenticated QUIC in Fabric lab only. Prefer HTTP/3 streaming first; custom ALPN only if measured benefit and interoperable spec. A dedicated lab listener (e.g. UDP 7443) avoids conflicting with edge UDP 443. Use standard TLS PKI and node actor-key proof binding; trust rotation, denylist and expiry checked. No self-signed acceptance without a pinned verified peer trust root. No early data.

Propose feature negotiation (protocol version, object format, max chunk and transfer sizes), manifest (repo stable id, refs, OIDs, pack hash/length, generation/signature), inventory/wants/haves, compressed Git pack stream, optional bounded checkpoint/resume after verifying immutable manifest; receipt and acknowledgment. Use standard Git pack creation/verification, quarantine incoming objects, check object closure and format, size/CPU limits, then atomic allowed ref update or read-only mirror promotion. Never apply remote authoritative writes without repository policy. Preserve SHA-1/SHA-256 object-format distinction and use SHA-256 independent transfer digests with signed manifests. Never claim that Git object hashes alone authenticate a peer.

Use fair stream limits; prioritize small control messages over large packs; avoid unbounded parallelism. Benchmark same corpus and conditions against HTTPS Git pack transfer. Release QUIC replication only if:
1. Standard Git paths remain functional.
2. Corrupted chunks, revoked peer, malicious manifest and quota overflow fail closed.
3. Interrupted read-only replica can resume or safely restart; no corrupt refs.
4. ≥ 15% p95 improvement in at least one realistic high-latency/loss workload or clear operational advantage, with no >10% regression on clean links / CPU budget (targets, not claims).
5. Independent implementations can interoperate with published protocol or native extension explicitly labeled experimental.

### 3.4 Measurement plan

Run HTTP/2 and H3 trials with identical hosts, cache state, certificates, dataset and concurrency. Benchmark 0/50/150 ms induced RTT, 0/1/3% loss, bandwidth cap 50/250/1000 Mbps; use Linux tc/netem only on disposable test links, never live network. Record 30+ repeated samples, p50/p95/p99 TTFB, handshake time, successful transfers, bytes, throughput, CPU per GiB, heap and memory, retransmits/loss, failure/retry. Compare fresh + reused connections and split traffic. Use curl build with HTTP3 support (`curl -V`); browser devtools protocol column; packet capture only in controlled lab, redact. Baseline on same host, then cross-region.

```bash
curl -V
curl --http3-only -fsS -o /dev/null \
  -w '%{http_version} %{time_connect} %{time_starttransfer} %{time_total}\n' \
  https://lab.giteon.example/healthz
curl --http2 -fsS -o /dev/null \
  -w '%{http_version} %{time_connect} %{time_starttransfer} %{time_total}\n' \
  https://lab.giteon.example/healthz
git -c http.version=HTTP/2 ls-remote https://git.giteon.example/test/corpus.git
```
Examples use reserved placeholder endpoints; change to verified test hosts. CI must handle lacking curl h3 support as explicit test-environment failure, not silently report successful H3. Test both direct and (if used) CDN paths [S13].

---

## 4. Hosting, networking and deployment

### 4.1 Node placement

| Node | Role | Allocate initially |
|---|---|---|
| A: 9950X, 128 GB, 2 TB NVMe | Hostile control/edge + Giteon main system project; separate DB roles, persistent volumes | Shared PG 24–32GB, Giteon 20–28GB, search 8–12GB, Hostile including metrics 8–12GB, host 10–16GB; remaining cache/headroom. Single shared budget (GHIC-1.6) |
| B: 9950X, 196 GB, 2 TB NVMe | Hostile-managed CI/build workers in disposable VMs, separate non-prod lab VM with synthetic data | Reserve ≥24 GB RAM & 4 logical CPUs for host and supervisor; start 4 Linux VMs at 4 vCPU/16GB each, up to 6 after CPU/IO measurement; no unbounded concurrency |
| Mac mini M5 Pro 48GB | Trusted Darwin build/test/signing (separate restricted signing worker) | One or two curated jobs based on memory; no forks or public workloads; keychain/credentials segmented |
| Zephyrus GPU laptop | Trusted CUDA/inference evaluation and agent workloads | 1 GPU job; confirm VRAM, OS/driver, power/thermal limits; offline tolerated |
| MBP M3 Pro | Local dev/admin | Management VPN; no production secrets in code; not public runner |
| Independent EU VPS | External probe, tiny public replica or test federation peer | Proposed 2–4 vCPU, 4–8GB RAM, 40–100GB NVMe; separate failure domain and credentials; approve subscription first |
| EU object storage | Live artifacts + separately protected backup bucket(s) | Begin 1 TB budget; quotas and lifecycle; offsite location from primary where practical |

No staging VM on B may contain production DB credentials, private snapshots or signing keys. Trusted workloads on B must be isolated from eventual public pool; move public untrusted CI to a dedicated compute host before broad signup. Separate private networking and credentials; runner outbound access only to job gateway/source/artifact endpoints, not production management VLAN. A/B under same operator are not independent federation. A spare VPS is not automatic HA. Dedicated recovery host required before calling this highly available.

### 4.2 Preflight inventory — owner + ops, GIT-000

Record actual operating systems, provider/network/firewall, public IPs, IPv6 availability, reverse proxy and Coolify versions, available memory/CPU, filesystem free space and IOPS, NVMe SMART/RAID, virtualization exposure, time sync, current services and ports, egress terms, DNS ownership, S3 endpoint and billing. Confirm backup credentials and restore target. Read-only commands (authorized hosts only):
```bash
uname -a
lscpu
free -h
lsblk -o NAME,SIZE,FSTYPE,MOUNTPOINTS
df -h
ss -tlunp
docker version
docker compose version
test -e /dev/kvm && echo KVM-device-present
timedatectl status
```
No output containing passwords/tokens in task issue or logs. If sudo, provider change, purchase, DNS update, migration or public exposure is necessary, obtain explicit approval.

### 4.3 Network/DNS

| Name (proposed) | Route |
|---|---|
| giteon.dev | public edge -> Giteon original web UI, same-origin API |
| git.giteon.dev | public HTTPS to Forgejo canonical Git transport + restricted/native UI fallback; public clone URLs and LFS resolve correctly |
| registry.giteon.dev | optional package/OCI route only after client auth/path tests; initial native Forgejo endpoint |
| docs.giteon.dev | static docs |
| status.giteon.dev | independent external status |
| giteon.org | governance/docs/project (optional) |
| disposable lab domain | test identity/federation, independent from production canonical actor domain |
| giteon.sh | CLI redirect if owned; no pipe-to-shell default |

Public ingress A: TCP80 for redirect/ACME; TCP443 + UDP443; optional TCP2222 for Git SSH (or :22 on dedicated address). Admin SSH on WireGuard only; if provider console recovery needed, restrict by IP. Private Postgres 5432, Forgejo container HTTP, Go services, metrics, admin API, Docker API not host published. B outbound runner connections to narrowly scoped gateway, no port forwards to CI guest. WireGuard addresses and ACL documented; don't use flat permissive mesh.

Canonical public URLs irreversible for federation identity; production Forgejo federation OFF. Keep lab on a domain that can be discarded [S8]. DNS A/AAAA only after verifying public routes and firewalls; no AAAA until validated. Verify Git SSH port in clone URLs; direct DNS for SSH rather than assuming HTTP proxy supports it. Limit body sizes separately for API and Git/LFS workloads.

### 4.4 Compose and provisioning

Repository deployment structure:
```
infra/
  ansible/{inventory.example,roles,playbooks}/
  compose/{core,foundry,lab,monitoring}/
  config/{forgejo,traefik,postgres}/
  scripts/{preflight,backup,restore,smoke,benchmark}/
  environments/{local,staging,prod}/
  runbooks/{upgrade,rollback,incident,restore,rotation}/
```

Deliver a validated Compose bundle as GIT-010 output, not as blind copy/paste commands. Core services: edge (or external existing Coolify edge), forgejo, postgres, giteon-api, giteon-worker, giteon-web, observability. Separate private bridge for database, no public container DB port. Use persistent external volumes or fixed host paths and documented owner UID/GID; local disk for Git and DB; disable anonymous registration and repository creation policies until approved; Actions disabled until trusted runner configured.

Configure Forgejo app.ini through supported env keys or mounted config [S2]: ROOT_URL, SSH_DOMAIN/SSH_PORT, DB host/user/name, storage, session, mail, trusted proxy headers, registration, actions. Do not leave installer publicly exposed or use placeholder passwords. Forgejo upstream storage covers LFS, packages, archives/logs/artifacts, not bare Git [S4].

**Coolify mode:** use the existing server/proxy if compatible. Deploy repo-linked Compose via Coolify, review generated compose, configure durable named/external volumes explicitly, inspect proxy's UDP mapping and HTTP3 static config. Coolify may rewrite names/networks [S14]; verify persistence through redeploy. Never run two ingress bindings on same ports. If managed edge cannot provide required HTTP3/UDP safely, run a separate edge on another dedicated IP or approved standalone Compose deployment; avoid disabling Coolify or disrupting other apps.

**Main instance Hostile mode:** HST-050 deploys a reviewed `giteon-main` system manifest through Hostile only after joint J2 acceptance. Core app Compose remains portable; disable bundled edge, map existing Hostile ingress routes, keep Git and PostgreSQL on durable local volumes, isolate database roles, preserve SSH/LFS canonical URLs. GIT-015 defines manifest, health/readiness, app backup hooks, required resource/secret refs and operator-only migration path. Bootstrap source, images and recovery docs must be independent of Giteon.

**Standalone mode:** Ansible prepares Linux host, rootless/non-root containers where compatible, volumes, firewall and reverse proxy; systemd/Compose ensures restart, health and log rotation. Use one pinned image manifest with digests, PG extended version support, and pinned runner registration version. All secret files mode 0600 / secret manager; no .env values in Git. Choose secret manager supported by actual environment.

Example environment key inventory (values from secrets store, no live values):
```
GITEON_PUBLIC_URL
FORGEJO_PUBLIC_URL
FORGEJO_INTERNAL_URL
POSTGRES_ADMIN_PASSWORD
FORGEJO_DB_PASSWORD
GITEON_DB_PASSWORD
OIDC_ISSUER / OIDC_CLIENT_ID / OIDC_CLIENT_SECRET
WEBHOOK_SIGNING_KEY
AGENT_ISSUER_SIGNING_KEY
S3_ENDPOINT / S3_BUCKET / S3_ACCESS_KEY / S3_SECRET_KEY
BACKUP_BUCKET / BACKUP_ENCRYPTION_KEY
SMTP_HOST / SMTP_USER / SMTP_SECRET
```

Physical disk budget: 2 TB decimal ~1.82 TiB before OS/filesystem use; monitor actual bytes. Use shared GHIC-1.6 cap: roughly 0.7–0.9 TiB Git, 200–300 GiB DB/index/log, 100–150 GiB Hostile images/registry and host/temp only if measured capacity permits; never allocate overlapping budgets, reserve at least 20% free. Revise after measurement. Alert at 70%, restrict bulk ingest at 80%, preserve ≥20% free for packs and maintenance. Per repo, package, LFS, artifacts and logs quotas; local workspaces on B deleted after jobs. Never run destructive cleanup against Git without maintenance plan, tested backup, and approval.

### 4.5 Hosting runbook: first deploy

1. GIT-000 preflight and owner sign-off; reserve approved test DNS, not prod. Determine provider/firewall UDP 443.
2. Create private repo if approved; lock dependency versions and release provenance; write compose, .env.example, README, Ansible. Review manifest. Generate local test certificates or use approved lab DNS.
3. Use a disposable development deployment. Run `docker compose config --quiet`; validate no host DB port, no secret literals, correct volume names. Start edge, DB, forge, then API/web/worker; require readiness and schema migration gate.
4. Bootstrap admin privately, rotate/bootstrap secret, enforce MFA where supported. Set user registration disabled. Verify Git over HTTPS/SSH and LFS. Run "hello repository" PR+trusted CI path.
5. On A only after approval and J2/HST-050: deploy the Giteon main system project via Hostile from independently mirrored signed images; provision private network and persistent volumes; set private admin endpoint; attach certs; check HTTP3/TCP fallback externally. Before that use independent Compose in lab only.
6. Pair Giteon and Hostile explicitly (GHIC-1). On B, Hostile provisions one trusted isolated repo-scoped Forgejo runner VM/pool for native workflow execution or accepts a direct Hostile OCI build intent; use one execution mode per run, no second scheduler. Test restricted ACL and resource caps; do not attach Mac/GPU until trust policy tested.
7. Test backup/restore to separate trusted isolated environment; compare object manifest, sample Git hashes, issue/PR and LFS retrieval. Require sign-off before importing real private repos.
8. Import one authorized public OpenClone repository; verify original license/authors/refs, default branch, Git LFS objects, releases and metadata map. GitHub import credentials scoped read-only and revoked after migration. Keep upstream remote and do not delete upstream.
9. Invite controlled alpha users. Monitor capacity, error rates, TLS, DB, S3 and CI; expand only after gate.
10. Set prod DNS, public enrollment, external peer access only under separate checkpoint approvals.

### 4.6 Backup and recovery

Forgejo spans relational metadata and file/object data; upstream recommends stopping it for consistent backup [S3]. Treat snapshot generation as coherent across both DBs, Git, config, LFS/pkgs/artifact manifests, signing keys and instance identity. Do not assume database replication equals repository durability.

- Alpha plan: quiesce writes and drain CI, block pushes/API writes; use tested filesystem snapshots or backup during maintenance; capture both DB backups plus consistent repo/config and object inventory/version references; write signed/checksummed backup manifest, restore service promptly. If no snapshot support, use a measured maintenance window; do not claim hourly backups until proven.
- Archive PostgreSQL WAL to encrypted backup storage and regular physical or logical backups with compatible restoration tool. WAL-only recovery cannot guarantee aligned Git/metadata. Use coordinated checkpoints. Verify backup server-side and offline recovery keys.
- Dedicated protected backup credentials/bucket, separate from application write/delete privileges; retention 7 daily, 4 weekly, 6 monthly initially; if supported test versioning/immutability and lifecycle interactions. Keep second copy separately controlled (encrypted). Don't put secrets unencrypted in S3.
- RPO target alpha ≤24h consistent snapshot; move toward ≤1h only once coordinated backup runs and drills justify. RTO target ≤4h after restoration rehearsal on known hardware; large restore constrained by network. No SLA until measured.
- On incident: freeze writes and fence primary, preserve evidence, assess latest coherent generation. Restore clean trusted node (never untrusted runner) under isolated identity; validate DB, refs, clone, issue/PR permissions, LFS, keys, runner token revocation. Promote only after sign-off; rotate compromised secrets; announce recovery. No automatic two-node failover. Test quarterly and after major upgrade.

---

## 5. Agent-native collaboration and Foundry

Agent principal, not human impersonation. Task lifecycle: draft -> assigned -> running -> proposed -> verifying -> accepted/rejected/expired. Task stores acceptance criteria, trusted base commit, budget, repo scope, allowed operations. Each lease carries short expiry, audience, issuer, nonce/JTI/lease id, per-repo/branch grants. Agent JWT signing keys rotated; revoke lease immediately at gateway; underlying forge credentials must match enforcement or block direct access. Do not put bearer tokens in Git remotes or logs. Human merge or explicitly authorized policy; agent cannot approve its own evidence to satisfy independent review. An expired agent can upload no new mutations. A signed receipt proves who asserted the result and integrity, not truth; independent runner and reproducible test verify claims.

Runner security:
- Forgejo runner is remote execution [S5]. Disable it until isolation verified. Use repo/org-scoped registration and rotate tokens. Do not run external PR workflows with secrets or on host.
- Built-in Forgejo Runner handles trusted native workflows first. Foundry submits logical run/constraints to the selected provider; Hostile alone owns placement and VM/job leases by architecture/OS, RAM, CPU, GPU, trust, quota/cache; separate logical workflow lease. A standalone provider is supported on independently managed hardware. Never double schedule. Jobs use scoped access + heartbeat/TTL/cancel; no permanent public ingress or automatic reassignment of non-idempotent side effects.
- Guest root does not imply host root; KVM/QEMU disposable image, read-only verified base, scratch disk, restricted egress, block metadata/admin/private RFC1918 routes (except explicitly necessary allowlisted services); no host docker socket, device mounts, privileged shared cache, shared SSH agent, or production secrets. Use separate safe cache per trust zone and digest verification. Firecracker requires confirmed virtualization and security configuration; not absolute containment [S12].
- Release signing only dedicated trusted workflow with explicit approvals, no secrets in fork builds. Pin workflow actions by immutable reviewed refs; audit dependencies. Do not assume full Actions compatibility.
- Native CLI command design: `giteon auth login`, `giteon repo import`, `giteon task create`, `giteon task claim`, `giteon proposal submit`, `giteon run watch`, `giteon node status`, `giteon mirror sync` (latter two future). Use OS keychain or secure permission file for user credentials; CI uses injected ephemeral credentials; device/browser flow implementation validated before release.

Invincible integration contract: OpenAPI or optional MCP adapter over same service layer, no independent authorization. Giteon leases task and returns base OID; Hostile issues a separate scoped compute lease; Invincible executes in an isolated workspace with allowed checkout/ref, uploads patch/result/evidence, reports terminal status. GHIC maps and reconciles task/job identities and receipts; do not equate Giteon merge with Hostile promotion. Giteon owns proposal and merge rules. MCP tools default read-only, scoped write tools explicit.

Genos later adapter contract: resolve ref, list changes, materialize read-only snapshot, submit proposal, evidence link and provenance IDs. Git backend first; define explicit semantic loss in Git/Genos bridge; no unconditional bidirectional conversion.

---

## 6. Federation, independence and security

ForgeFed specifies software collaboration vocabulary over ActivityPub [S7]. Forgejo's federation implementation is experimental, including moderation/access-control gaps and potential incompatible domain usage [S8]. Do not activate upstream experimental federation on production identity domain.

### Identity and data authority

Instance URI + local stable UUID, actor canonical HTTPS URI; human handles such as @user@giteon.dev are discovery labels, not sole cryptographic identifiers. Actor signing keys, rotation/revocation, documented proof of migration. Distinguish SSH auth keys, code signing keys, machine credentials and federation signing keys. Identity discovery and key fetch protected by outbound policy; no central registry required. Document capability and protocol versions.

Home node authoritative for issue/PR/repo policy, refs, releases and ACL. Foreign forks and mirrors may be operated independently; authoritative merge only at home, under current policy. Public repo opt-in mirror verified by manifest and immutable objects; owner disappearance still allows forks, but canonical merges pause until documented migration. No multi-master mutable references, shared Postgres across operators, global blockchain or global consensus. Cross-node data must have explicit retention and moderation; deletion tombstone does not erase existing copies.

### Delivery contract

Signed public events: event id (URI), actor id, type, object id, revision, time, target, schema version, digest/signature; implement standard chosen HTTP message signing/profile rather than undocumented bespoke authenticity. Use public allowlist, size/depth/rate caps, clock window and verified key rotation. Outbox at-least-once delivery with bounded exponential jitter, DLQ and operator retry. Receiver dedup unique event id; same id diff content reject; buffer out-of-order revisions or re-fetch state; reconcile on interruption. Authenticate remote actor and authorize locally (signing != permission). Acknowledge only after durable inbox commit. Disallow remote content from automatically becoming trusted executable input.

SSRF defenses: allow only validated HTTP(S) destinations, deny private/link-local/metadata addresses and invalid schemes after DNS resolution, constrain redirects and re-resolve/revalidate, limit body/time/decompression; safe JSON-LD/context resolution with pinned allowlist, no arbitrary recursive fetching. Sandbox Git object validation; spam/rate limits, block/mute domain/actor, operator takedown queue. Audit false positives and appeals. Federation neither grants permission to private repos nor advertises metadata for private repositories.

Public beta first: actor discovery -> follow public project -> issue/comment -> remote PR (immutable base/head OIDs + fetch quarantine + local review) -> public mirror -> searchable public catalog. Private federation postponed pending explicit trust, encryption, key management, revocation limitations and review. Test two controlled nodes, then independent external operator, then independent implementation; label only tested interoperable operations. Later optional Radicle bridge for opt-in public Git mirroring; separate identity mappings and authorization; no promise of Radicle compatibility until evaluated.

---

## 7. Security baseline, SLOs and acceptance budgets

Threats: account takeover; IDOR/ACL bypass; cross-tenant search and log leakage; SSRF and malicious federation payload; Git/LFS malformed inputs; replay on transport; runner escape and supply-chain compromise; data loss; UDP/L7 DoS; compromised node/keys.

Controls:
- MFA for admin, least privilege and per-repo roles; protected main branches, required tests and independent review, signed changes where policy permits. Secure cookies, CSRF, XSS-safe Markdown/rendering; no raw HTML from untrusted sources; strict CSP; API authz in each handler and in downstream forge.
- No secret output in telemetry; log structured audit events and bounded metadata; separate logs from untrusted diff contents; do not expose source/private data via exception messages, activity, search, caches or thumbnails. Limit uploads, quotas, object type and content checks.
- Dependency pinning, automated CVE scan, SBOM, image signing, documented provenance, staging upgrades and rollback. Backup/gate irreversible DB schema migration, prefer forward fix or tested coordinated restore; no downgrade against incompatible schema. Private vulnerability reporting and incident response. Review open-source upstream licenses and registry content abuse policies before public hosting.
- Gate public CI on security review by a qualified reviewer + host isolation test. Do not interpret scans as proof of safety.
- Sentry-style client errors optional, privacy redaction mandatory; telemetry opt-in for independent operators.

**Proposed targets (not benchmarks or guarantees):**
| Metric | Alpha gate / stretch |
|---|---|
| Warm repo overview | p95 backend <200ms at 50 concurrent authorized sessions, representative corpus; UI LCP p75 <1.5s lab on warm broadband / <2.5s mobile target |
| Common API | p95 <150ms read at 50 clients, exclude large streaming, publish p99 and error rate |
| Git | clone/push 10MB/100MB/1GB corpus on H1/2/SSH; no >10% p95 regression vs direct Forgejo baseline; measure pack CPU and disk writes |
| Large artifacts | stream 1GB with bounded memory per transfer (<64 MiB above baseline target), no load entire payload; verify S3 digest/large-upload multipart where supported |
| Load | 1,000 synthetic repos, representative 1/10/100MB mix, 50 concurrent reads, 10 concurrent clone/fetch, 4–6 workers; grow after measured IO |
| QUIC | H3 negotiation confirmed; TCP fallback if UDP drops; replay test passes, small/large requests work both transports |
| Search | authorized p95 <500ms over pilot corpus, zero private object leakage on auth change |
| CI | p95 queue <30s when free compatible worker; cancellation within 30s target; no secrets/tenant cross-access |
| Federation | duplicate/reordered/malicious deliveries correct, retry outage recovery; 99% accepted valid small events ≤30s in healthy test network |
| Availability | 99.5% target alpha excluding agreed maintenance; report actual availability; do not claim HA |
| Recovery | coherent RPO ≤24h alpha; RTO ≤4h after drill; later tighten |

Metrics: H3/H2 negotiation share; handshake RTT, retry, rejected early data, error rate, p95/p99 endpoint latency and egress; Git clone/fetch/push durations, pack generation, IO pressure; DB query latency, lock contention, WAL/checkpoint age, pool saturation; filesystem cap; runner queue/lease/heartbeat/VM destroy results; federated outbox age and DLQ; backup age; external probe TLS and status. Alerts on disk >70%, backup late, cert expiry, abnormal 5xx, runner isolation error, unexpected queue lag. Use low-cardinality labels (no arbitrary repo names/user IDs). Baseline for every PR with performance-sensitive hot path; store benchmark configs/results.

## 8. Implementation repository and agent working agreement

```
giteon/
  AGENTS.md
  README.md
  LICENSES/
  apps/web/
  cmd/giteon/
  cmd/giteond/
  internal/{forge,auth,tasks,worker,foundry,search,telemetry,federation,replication}/
  api/openapi.yaml
  db/migrations/
  protocol/{spec,schemas,vectors}/
  integrations/{invincible,genos}/
  infra/
  docs/{adr,runbooks,operator,security}/
  tests/{unit,integration,e2e,security,performance,conformance}/
```

Create one PR per bounded work package, with issue id, ADR if decisions changed, tests and reproducible evidence. Agent instructions: never write secrets; never request production credentials from a model prompt; no live deployment/DNS/purchase without approval; inspect existing repo if found; use real upstream version docs; preserve Git compatibility; don't invent benchmark results; don't claim protocol conformance without test; use deterministic synthetic fixtures and permission-negative tests. Require review from maintainer independent of author for auth, federation, CI isolation, migration, transport and recovery changes.

Parallel workstreams (human/agent assignment proposed, not already started):
- **Core**: upstream adapter/API/DB + tests.
- **Experience**: Giteon distinct web/CLI; use mocked OpenAPI fixtures until core contract ready.
- **Infra**: Compose/preflight/TLS/UDP/observability/backup scripts.
- **Foundry/security**: test isolation and identity contracts; no live untrusted job.
- **Fabric research**: protocol/failure vectors, test nodes only until dedicated milestone.

Use CI forward-only dependency graph; independent agents work separate branches/worktrees; merge behind feature flags. Maintain issue status, owners and artifacts in Giteon once stable; GitHub remains temporary bootstrap/backup and permitted source import. Do not remove upstream hosting or lock yourself out.

## 9. Ordered work packages (coding-agent docket)

Every work package requires code/config/docs plus tests, actual evidence, and reviewer sign-off. Estimates are planning ranges, not commitments. Priorities P0 security/launch-critical; P1 adoption; P2 experimental.

| ID | Priority / dependency | Scope and deliverable | Acceptance / evidence |
|---|---|---|---|
| GIT-000 | P0 / none | Inventory actual machines, access, domain, existing repos; ADR 000 architecture/trust/hosting, owner approvals | Inventory without secrets; chosen deployment mode, actual free disk/ports/network; no live changes |
| GIT-001 | P0 / 000 | Bootstrap mono-repo, license review, architecture and root AGENTS.md; CI lint/build/test, local dev fixtures | Clean checkout reproducible; forbidden-secret check; ADRs reviewed |
| GIT-009 | P0 / 001 (parallel HST-009) | Freeze GHIC-1 OpenAPI/schema/vectors; define provider interface and fixtures | Lock matching contract SHA-256, mocked tests independent of Hostile |
| GIT-010 | P0 / 001 | Compose core + Ansible inventory; persistent volumes; version/digest lock; health checks; environment validation | Local smoke deployment; DB private; restart retains repo/issue; no plaintext credentials committed |
| GIT-011 | P0 / 010 | Edge HTTP/3, TCP fallback, TLS config, port/security checks; telemetry h3/h2 | Actual curl h3-only and browser negotiated H3; TCP fallback under blocked UDP; mutations cannot be accepted as 0-RTT |
| GIT-012 | P0 / 010 | Forgejo bootstrap, supported app.ini, Git SSH/HTTPS, LFS, private registration, protected branches | Clone/push/PR/merge on authorized repo; unauthorized private fetch and upload denied; persisted volume |
| GIT-013 | P0 / 010 | Backup/restore scripts with coherent generation manifest, independent storage credentials | Restore into isolated trusted host; match refs, DB, issue/PR and LFS sample; record RPO/RTO |
| GIT-014 | P0 / 010,011 | Observability, external health probe, alert rules, dashboard | Trigger cert/disk/backup/5xx test alert without live damage; no sensitive logs |
| GIT-015 | P0 / 010,012,013 | Portable Giteon system-project manifest, backup hooks and independently mirrored image lock for HST-050 | Compose standalone boot and Hostile render contract; stable volumes and DB roles, Git/SSH/LFS routes, no bundled ingress conflict |
| GIT-020 | P0 / 001,012 | Go API scaffold, Forgejo adapter, session/identity, ACL middleware, OpenAPI, migrations | Same-user auth, unauthorized repo denial across endpoints and direct paths, no admin PAT browser, contract tests |
| GIT-021 | P0 / 020 | Webhook inbox/outbox, retry/dedup, reconciliation worker | Duplicate/reordered/dropped hook fixtures; consistent state after outage; DLQ and visibility |
| GIT-022 | P1 / 020 | Repository UI, original navigation, tree/blob/commit/diff/PR/issue routes, responsive accessibility | End-to-end private/public access test, virtualization large diff, keyboard navigation; no fake buttons |
| GIT-023 | P1 / 020,022 | Native CLI and migration/export | GitHub-to-Giteon permitted test repo mapping refs/tags/LFS/release metadata/issues; export restore clone; no original delete |
| GIT-024 | P1 / 020 | ACL-safe search and packages integration, quotas and artifact retention | ACL revocation invalidates access, package pull and LFS digest match, limits enforced |
| GIT-029 | P0 / 009,020,021 | Implement GHIC client, mapping, source grant, idempotency, events and verified evidence/ACL | Mock Hostile contract + negative cases; independently tested pairing/revocation and reconciliation |
| GIT-030 | P0 / 012,010 (Hostile HST-030 / 043 for integrated path) | Native trusted runner workflow coordination, Hostile VM pool adapter; standalone restricted runner fallback | Hostile owns VM lifecycle; one execution mode; no secret/host socket/metadata access; synthetic jobs |
| GIT-031 | P1 / 030 | Logical workflow dispatcher/provider state, cancellation, status/logs and artifact receipts; Hostile supplies actual capacity and quotas | Lease expiry/retry/cancel and reconnect tested; no duplicate external side effects; storage capped |
| GIT-032 | P1 / 030 | Optional restricted Darwin/GPU runners, OS-specific labels | Trusted workload only, keys isolated, offline gracefully excluded; doc actual hardware/driver |
| GIT-034 | P0 / 029,030,031 + HST-043 | Joint J2 contract and outage test in independently booted lab; preview, receipt, candidate and revoked mappings | GHIC suite passes, verified exact OID, no automatic merge/promote, duplicate/reorder recovery; independent fallback |
| GIT-035 | P0 / 015,034 + HST-050 | Accept Giteon main instance hosted by Hostile, authorized OpenClone pilot | Coherent restore, Git/PR/LFS/H3/SSH, independent recovery rehearsal; owner sign-off |
| GIT-040 | P0 / 020,021 | Machine-principal registry, keys, scoped expiring OAuth/JWT integration, task ACL | Revoked/expired/wrong audience lease denied; cross-repo forbidden; verify direct forge paths cannot bypass |
| GIT-041 | P1 / 040,031 | Task lifecycle, proposal comparison, evidence signatures and acceptance policy | 2 independent agents submit same-base proposals; conflicting commits compared; only authorized human/policy merges, stale base detected |
| GIT-042 | P1 / 041 | Invincible integration and secure API/MCP tool contract | One full issue -> lease -> isolated change -> verified proposal -> reviewed merge; no implicit grant |
| GIT-043 | P1 / 041 | Agent budgets, provenance UI, audit and export task history | Token expiry, resource cap, redaction, evidence digest verification and independent receipt |
| GIT-050 | P2 / 021,024,013 | Disposable federation lab, two nodes, protocol ADR, ForgeFed mapping, public actor discovery | Lab identities independent, signed identity/key rotation tested; production federation OFF |
| GIT-051 | P2 / 050 | Bounded inbox/outbox, message authenticity, ACL, moderation and SSRF | Replay/id collision, blocked actor, malformed/decompressed oversized input, DNS redirect/private destination denied; retry after outage |
| GIT-052 | P2 / 051 | Cross-instance public issue/comment and PR | Remote immutable OID fetched in quarantine, authorized local policy applies; no private data exported; no silent automatic merge |
| GIT-053 | P2 / 051 | Signed opt-in read-only mirrors, backup migration protocol | Source outage leaves mirror readable; malicious/corrupt pack rejected, canonical merge paused; migration controlled |
| GIT-054 | P2 / 053,011 | Native QUIC streaming experiment and H2 baseline benchmark | Integrity, interruption/resume, denied peer, fallback; performance gate in §3.3; no unsupported conformance claim |
| GIT-055 | P2 / 052,053 | Independent operator conformance kit; optional external ForgeFed implementation tests | Outside operator runs node independently; direct peer operations documented; no mandatory giteon.dev login/index |
| GIT-060 | P2 / 055 | Atlas public indexing and opt-out; operator portability and federation documentation | Two independent indexers, source removal policy, no private entries, result attribution |
| GIT-061 | P2 / 041 | Genos backend spike via adapter, version semantic contract | Git backend unaffected; native history semantics verified; explicit unsupported conversion cases |
| GIT-070 | P2 / 030,055 | Public runner risk review and dedicated hardware proof; signed reproducible builds | Qualified security sign-off, separate host/trust network, tenant/budget policy; optional, not default |
| GIT-090 | P0 / phase dependent | Release candidate QA and incident/rollback drill | No critical open defects; permissions and recovery gates; signed images/manifest, owner authorizes rollout |

### Test suite minimum

Unit: ACL matrix incl. owner/admin/maintainer/member/outside/revoked/agent scopes; event idempotency; immutable OID parser; budget and expiry; signature/digest and invalid inputs. Integration: pinned forge API contracts, SQL migrations both clean and previous supported version, Postgres recovery, S3 compatibility, Git H1/H2/SSH push/clone, H3 edge, LFS, SSH host verification, action policy. E2E: full user onboarding/import/PR/review/merge/release/export, agent task, cross-node public issue/PR and mirror when enabled. Security: cross-repo/cross-org isolation, predictable IDs, search/cache leakage, CSRF, XSS, invalid tokens, malicious repo and archive, fork workflow secret exfil attempt in controlled fixture, QUIC early-data replay, UDP fallback, SSRF, failure modes. Operational: kill service in lab, missed hooks, S3 unavailable, runner loss, disk quota, restore and rollback. Performance: reproducible protocol matrix §3, no fabrication.

**Merge policy:** mandatory build + lint + test + review; security-sensitive tasks two independent reviewers when feasible; document compensating gate if one unavailable. Regressions fixed or explicitly blocked; no weakening tests to pass. Release candidate promoted same image digest from staging. New migration backward-safe when possible. For destructive restore or production rollback use incident runbook and explicit permission.

---

## 10. Roadmap, milestones and release gates

The schedule assumes founder plus multiple coding agents and available human code/security review. It is an order-of-magnitude planning estimate; start only after GIT-000. Parallelize where dependencies allow but do not compress security verification.

| Calendar relative to kickoff | Milestone | Work packages | Exit gate |
|---|---|---|---|
| Day 1–3 | M0 architecture/inventory | 000–001 | Confirm domains, servers, deploy mode, upstream release; repo/bootstrap reviewed |
| Week 1–2 | M1 independent private forge (lab) | 009–015,020 | HTTP/3 plus TCP and Git SSH proven, coherent restore; local Forgejo. Hostile independently develops runtime/build; no open registration |
| Week 3–5 | M2 paired integration lab (J2) | 021–024,029–031,034 + HST-043 | Direct build/receipt/private preview and rollback, partner absence; no real prod migration |
| Week 5–8 | M2b first Giteon instance (J3) | 035 + HST-050/051 | Authorized OpenClone pilot, tested restore, independent bootstrap/export, real prod rollout only on approval; distinct UI/CLI and trusted runner |
| Week 7–12 | M3 agent-native beta | 040–043 | Full Invincible task with scoped identity, competing proposals and evidence; revocation tested; invited projects only |
| Month 4–6 | M4 federation lab/beta | 050–053 | Cross-node public issue/PR/mirror across two nodes; moderation, duplicate events, outage, private leakage tests; no production identity risk |
| Month 6–9 | M5 QUIC native + external operator | 054–055 | QUIC prototype benchmark + integrity gates; independent non-Giteon operator successfully contributes; publish protocol vectors |
| Month 9–12+ | M6 open network | 060–061,070 optional | Operator docs, Atlas optional, Genos adapter if ready, external security review before public CI |
| Each release | Audit / recovery | 090 | Staging smoke, rollback/restore, measured targets, sign-off |

**Go/no-go decisions:**
- M1: Forgejo + Go facade are enough; avoid full rewrite. Go forward only with healthy persistence and backup restore. If app-native H3 blocked by current proxy, test a dedicated lab edge and decide approved prod change.
- M2: prove user adoption through OpenClone projects, not UI screenshots. If import metadata incomplete, document preserved/lost fields and stage migration safely.
- M3: if least privilege cannot be enforced, restrict agent gateway or defer write capability; do not launder admin access behind opaque service token.
- M4: no production federation until interop, abuse handling, privacy, and recovery; experiment in isolated domain.
- M5: if native sync shows no practical win, retain HTTP/3 federation and standard Git, close prototype or defer. Independent operation matters more than bespoke transport.
- M6: public registrations and public arbitrary build compute are separate product/risk decisions; initially no public arbitrary compute.

### First 10 working days — concrete sprint

Day 1 inventory + ADRs + project bootstrap. Day 2 pinned Forgejo/Pg/Compose local stack, test repository. Day 3 Git HTTP and SSH, ACL and admin lock-down. Day 4 QUIC edge, verify real protocol, fallback and replay. Day 5 backups, recovery dry run, monitoring. Day 6 OpenAPI/auth and Giteon repository endpoint, design shell. Day 7 workflow security + Hostile provider mock/independently isolated lab VMs; no competing B scheduler. Day 8 issue/PR UI basic happy path + negative tests. Day 9 clone/import/export synthetic corpora, baseline metrics. Day 10 staging demo, defect triage, approval checkpoint before real import/production. If dependencies or reviews delay, move date, not gate.

---

## 11. Hosting costs, capacity and scale triggers

No new resources have been ordered. Existing server rental, connectivity, domain costs and power are excluded because actual contracts are unknown. Hetzner published 2024 introductory pricing of €4.99/month including 1 TB storage and 1 TB egress, plus excess usage; current provider page retains included quotas but exact current regional price must be checked in console before purchase [S15]. Avoid assuming introductory price remains valid.

| Incremental item | Planning allowance / month, ex VAT | Assumption |
|---|---:|---|
| Object storage | €5–25 | 1–3 TB equivalent + limited egress, confirm current account pricing and immutable retention |
| Independent small VPS/probe | €5–15 | Estimate; actual available provider/region not selected |
| Transactional email / monitoring | €0–15 | Start with existing service and low volume |
| Total incremental pilot budget | €10–55 | Estimate only; no dedicated public CI host, existing compute/domain/traffic costs excluded |

Use storage formula with live quoted rates: base + max(0, stored TB-hours minus included) × rate + max(0, egress TB minus included) × rate + applicable other charges. Alert at 70% quota/budget; require owner approval for paid scale. Estimate backup storage separately, account for retention and immutable versions. Public clones and CI caches can dominate egress; benchmark actual. Don't treat ordinary Git repos as S3 files.

Scale triggers: disk >70% -> add NVMe capacity or move cold artifacts/quota review; PG p95/cpu sustained and lock pressure -> tune indexes/queries/pool then dedicated DB host; frontend CPU after measured profiling -> stateless replicas; runner wait >30 sec free capacity target unmet -> add compatible runners, not central app scale; external egress saturation -> verified public cache/mirror or more bandwidth; public traffic or hostile CI -> dedicated compute isolation, abuse budget, on-call. Need independent second trusted recovery host for stronger availability. No K8s until repeated operator pain and proven need.

---

## 12. Source register (reviewed 2026-12-30)

These are implementation references, not proof that any deployment exists. Review pinned/version-specific docs at build time. Keep exact versions and commit digests in lockfile.

- [S1] Forgejo releases, support windows — https://forgejo.org/releases/
- [S2] Forgejo Docker install/config — https://forgejo.org/docs/latest/admin/installation/docker/
- [S3] Forgejo backup consistency/restore — https://forgejo.codeberg.page/docs/latest/admin/setup/backup/
- [S4] Forgejo storage and S3 subsystem scope — https://forgejo.org/docs/latest/admin/setup/storage/
- [S5] Forgejo Actions admin, runner remote-execution boundary — https://forgejo.org/docs/latest/admin/actions/
- [S6] Forgejo Authorized Integrations — https://forgejo.org/docs/latest/user/api/authorized-integrations/
- [S7] ForgeFed protocol spec — https://forgefed.org/spec/
- [S8] Forgejo FAQ on experimental federation — https://forgejo.codeberg.page/faq/
- [S9] RFC 9114 (HTTP/3, 0-RTT anti-replay) — https://www.rfc-editor.org/rfc/rfc9114.html
- [S10] RFC 9001 (TLS/QUIC) — https://www.rfc-editor.org/rfc/rfc9001
- [S11] Git HTTP config documented versions — https://git-scm.com/docs/git-config/2.56.0.html
- [S12] Firecracker KVM microVM architecture — https://firecracker-microvm.github.io/
- [S13] curl --http3 and --http3-only, build support/fallback — https://curl.se/docs/manpage.html
- [S14] Coolify Compose storage and deployment — https://coolify.io/docs/docs/applications/builds/docker-compose
- [S15] Hetzner object storage pricing — https://www.hetzner.com/storage/object-storage/pricing/ ; historical price https://www.hetzner.com/pressroom/object-storage/
- [S16] Traefik entryPoints / H3 UDP and TLS — https://doc.traefik.io/traefik/reference/install-configuration/entrypoints/
- [S17] quic-go HTTP3 server, explicit early data config — https://quic-go.net/docs/http3/server/
- [S18] Forgejo reverse proxy — https://forgejo.org/docs/latest/admin/setup/reverse-proxy/

### Owner decisions before production

- Agree GHIC pairing policy, shared J2 acceptance and HST-050 first-instance cutover; keep standalone recovery manifests and independent release artifacts.

- Confirm domain ownership and canonical naming; authorize lab DNS and public IP/port setup.
- Confirm actual server role/access and primary/backup provider/failure domains; authorize storage/VPS spend and backup location (or use verified existing).
- Choose source repository/organization, visibility, maintainer policy, license and whether to create a Forgejo fork only if API gaps justify it.
- Approve private OpenClone pilot repositories and migration/export rules; never delete originals during pilot.
- Review privacy/security and public hosting moderation policies; approve public registrations and any public runners separately.

**Handoff:** Start with GIT-000, then 001/010. Ship the working transport, backup and Git basics before scaling. This is a specification and operations plan; example snippets are illustrative and have not been run on the actual servers. All performance numbers are targets or estimates. Do not present this docket as a completed deployment.
