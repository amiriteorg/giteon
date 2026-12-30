# GHIC v1alpha1

The wire contract between Giteon (source, review, merge) and Hostile (builds, previews, deployments).
It fills in section GHIC-1 of both implementation dockets, revision 1.1, 2026-12-30.

**Status: proposed.** It becomes frozen when both owners approve this folder's hashes. Until then,
nothing may depend on it outside a lab.

Both repositories carry this folder byte for byte. `SHA256SUMS` locks it, and each side's tests check
the lock. Nothing here is fetched at run time.

| Path | Content |
|---|---|
| `openapi/` | The calls each side serves |
| `schemas/` | JSON Schema 2020-12 for every message |
| `states.json` | Allowed state changes |
| `vectors/` | Messages that must be accepted or refused, signatures, and request sequences |

## Rules the schemas cannot express

**Identity.** Each side presents a JWT for one connection and one audience, valid for at most 600
seconds, with at most 60 seconds of clock difference. The receiver checks the issuer, audience,
connection, key and scope against its own records. Mutual TLS may be added. It does not replace the token.

**Requests are closed, responses are open.** A request with an unknown field gets 422, so a caller
cannot slip in a claim such as `trust_class`. Readers ignore unknown fields in responses, and unknown
values in the lists of a capabilities answer.

**Trust class.** Giteon classifies the commit when the grant is redeemed and returns the result in the
`Ghic-Trust-Class` header, for both forms of source. Hostile applies the lower of that and its own
policy. The order, from low to high: `fork`, `proposal`, `approved_branch`, `operator_system`. Without a
valid header the build fails.

**Idempotency.** `Idempotency-Key` equals `request_id` (or `attempt_id` for a redemption). A
refused request does not use up its key. For an accepted one, the server stores the key, the operation
and the SHA-256 of the raw body in the same transaction as the change itself, before it answers. A used
key counts once per connection, across all operations. The same key, operation and bytes return the
original resource in its current state. Anything else under a used key gives 409. A retry must therefore
resend identical bytes.

**Source.** `snapshot` is a Git pack with exactly one commit, its trees and its blobs. The receiver
writes the commit id to `.git/shallow`, runs `git index-pack --strict`, and checks out that id, so Git
verifies every byte. `git` returns a credential that can read the whole repository. Giteon offers it only
where the connection may read the whole repository. LFS objects and submodules are not included in
v1alpha1: Giteon refuses the build if the commit needs them. Giteon states its largest snapshot as
`max_snapshot_bytes`, checks it before it asks for a build, and answers `source_too_large` if a snapshot
exceeds it after all. The receiver stops reading at that size.

**Events** follow [Standard Webhooks](https://www.standardwebhooks.com/): HMAC-SHA256 over
`{webhook-id}.{webhook-timestamp}.{raw body}` with a secret of at least 32 random bytes per connection.
The receiver
1. verifies the signature over the raw bytes, in constant time, and refuses timestamps more than 300
   seconds away;
2. checks that `connection_id` matches the route, `issuer_instance_id` the paired peer, and `request_id`
   and `repo_id` its own records;
3. stores the event before answering 204. The same `event_id` with the same bytes is ignored. With other
   bytes it gets 409 and an audit entry;
4. ignores a `revision` that is not newer than the last one it applied, and reads the resource when a
   revision was skipped.

A retry keeps the id and the body and gets a new timestamp and signature. During a key change the
sender signs with both keys. An event never merges, promotes or passes a check by itself.

**Receipts** are [in-toto statements](https://github.com/in-toto/attestation) in a
[DSSE](https://github.com/secure-systems-lab/dsse) envelope, signed with Ed25519 by a Hostile component
that no build can reach. Before Giteon marks a check as passed, it verifies the signature with a key
pinned for the connection. It compares the connection, project, environment, request, commit, recipe and
policy with what it asked for, and the attempt and image with the build it read. The outcome has to be
`passed`. A valid signature alone is not enough.

**Logs** can show source code, so `logs:read` is granted separately. A part holds at most 256 KiB. Every
part except the last has `next`, so a reader can follow a running build. The text comes from a build and
is not trusted: escape it before showing it.

**Errors.**

| Status | Codes |
|---|---|
| 401 | `unauthenticated` |
| 403 | `forbidden` |
| 404 | `not_found` |
| 409 | `idempotency_conflict`, `stale_generation` (with `current_generation`) |
| 413 | `request_too_large` |
| 422 | `invalid_request`, `unsupported_contract`, `unsupported_feature`, `source_too_large` |
| 429 | `rate_limited` |
| 500 | `internal` |
| 503 | `unavailable` |

A reader treats a code it does not know by its status. It retries 429, 500 and 503 with growing pauses,
and a change only with the same key and bytes.

**Previews** end at their TTL, at most 7 days. Closing a pull request does not end one earlier in
v1alpha1.

**States.** `states.json` lists the allowed moves. An attempt that ended never changes. A retry is a
new attempt. `unknown` is never sent. A reader shows it when it cannot reach the owner.

**Secrets.** Only `source-git-credential` carries one. No other message, event, error or log may.

## Choices that go beyond the docket

Both owners need to agree to these explicitly.

1. **No `payload_digest` field in events.** A body cannot contain its own hash. The signature covers the
   raw bytes, and the receiver stores the body's SHA-256 to detect conflicts.
2. **`status_path` instead of a status URL.** Paths are resolved against the configured base URL, so a
   response cannot point the other side at another host.
3. **The receipt is part of the build** (`GET /v1/builds/{id}`). The docket names a `receipt_ref` but no
   call to resolve it.
4. **Sandboxes are not in v1alpha1.** The docket makes them optional and later. A capability with that
   name is not defined yet.
5. **`urn:ghic:` names.** They can stay when a domain is chosen. No project domain is used,
   because giteon.dev and giteon.org were not registered when this was written.
6. **A trust class `proposal`**, for a pull request from a branch of the same repository. The docket
   names only forks, approved branches and the operator's own systems.
7. **A call for logs**, `GET /v1/builds/{id}/logs`. The docket allows reading them but names no call.
8. **A deployment state `superseded`.** When a new deployment becomes active, the one it replaces becomes
   `superseded` in the same transaction, and both send an event. After a rollback, the one that was
   rolled back is `rolled_back`, and a new deployment carries the older release. A candidate that is never
   deployed ends as `failed` with the code `approval_denied`, `approval_expired` or `replaced`.
