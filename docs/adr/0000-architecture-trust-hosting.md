# ADR 0000: Architecture, trust and hosting

**2026-12-30. Accepted by the owner, who left the backups and the license to the agent.** Work package
GIT-000. Every change to a server, DNS or an account still needs its own approval.

## Decision

- Forgejo, unmodified, holds repositories, accounts and permissions. Giteon's own service, `giteond`,
  uses its supported interfaces and keeps its own data in a separate database.
- The core (PostgreSQL, Forgejo, `giteond`) and the edge (Traefik) are separate Compose files. Where
  another proxy already owns ports 80 and 443, the edge file is left out.
- There are three trust zones: the edge, the runtime with its database, and compute. Code from a
  repository runs only in compute, and compute never holds production data or credentials.
- Hostile runs builds; Giteon decides what to build and whether to merge. The contract is
  `protocol/ghic/v1alpha1`. Each works without the other.

## Where it will run

**On a new server of its own, called C here.** The owner decided this on 2026-12-30 and sets it up. The
docket planned to use an existing server, which would have meant sharing ports 80 and 443 with other
applications. Host names and addresses stay out of this repository.

C holds the forge, its database and the edge. Builds run code from repositories, so they stay on another
machine, as the docket requires. Before Giteon is installed on C:

- No CI runners, and nobody but administrators can reach Docker, because that is the same as root.
- TCP 80 and 443 and UDP 443 are free on the host and open at the provider. SSH for administrators is
  reachable over a private network only.
- `net.core.rmem_max` and `net.core.wmem_max` are at least 7,340,032, as quic-go recommends for HTTP/3. Linux
  often allows only 212,992.
- The disks are mirrored, with at least 20% kept free.
- `infra/ansible/playbooks/preflight.yml` has recorded ports, disks, memory and buffers. It can't see the
  provider's firewall or who may use Docker, so check those by hand. It only reads, but every run on a real
  server needs the owner's approval.

If Hostile runs on C as well, one edge serves both on one address, and Giteon leaves its own out
(`GITEON_EDGE=off`). Whichever edge serves Giteon has to follow [ADR 0002](0002-edge-transport.md) and pass
`tests/lab/transport_test.go`.

## Domain

`giteon.sh`, in place of the docket's `giteon.dev` and `giteon.org`. It was registered on 2026-12-29.

| Name | Use |
|---|---|
| `giteon.sh` | Web interface and API, and the instance's name in a federation |
| `git.giteon.sh` | Git over HTTPS and SSH |
| `docs.`, `status.`, `registry.giteon.sh` | As in the docket |

- The name in a federation can't change later. The registration ends on 2027-12-29; if it lapses, the next
  owner of the domain becomes this instance. It must renew automatically.
- Federation is tried out on another domain first. None is chosen.
- The contract with Hostile uses no project domain, so nothing in it changes.

## Repository

`github.com/amiriteorg/giteon`, public.

- **On GitHub, not on a forge we run**, so the instructions for rebuilding a forge survive the loss of one.
- The Invincible kit is not installed. `make check` and the lab tests are the gate for now.

## Still needed from the owner

- Approval to open server C to the internet and to point the domain at it. Giteon was installed there on
  2026-12-30, with the owner's approval, for a private network only.
- A machine that checks from outside ([ADR 0005](0005-monitoring.md)).
- A storage bucket for backups ([ADR 0003](0003-backup-format.md)).
