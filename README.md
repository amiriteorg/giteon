<img src="internal/web/static/card.png" width="600" alt="Giteon. Above the name is an engraving of a trunk with wings and roots.">

# Giteon

A Git-compatible software forge that people and coding agents share. It runs on
[Forgejo](https://forgejo.org) and adds a control plane, an HTTP/3 edge, and a contract for isolated
builds on Hostile.

**This is in development, and nobody can register yet.** The lab runs a private forge on your machine:
repositories, Git over HTTPS and SSH, LFS, reviewed merges, tested backups, and monitoring with alerts. The
same setup [installs on a server](docs/runbooks/server.md). Giteon's own part is young: people sign in with their
forge account and see their repositories, on a page and through [an API](api/openapi.yaml), which also tells what has
changed in them. [Agents](docs/agents.md) are members too: a person lets one into a repository for a while, and it
pushes to branches of its own. People give issues to several agents as a task, compare what they propose, and merge one. Agents
find their tasks [with tools](docs/agents.md#with-tools) that Claude Code and others can use. [A record](docs/record.md) says who did what. There is no command line, CI runner or federation yet.
[docs/status.md](docs/status.md) says what is done and how it was checked.

## Run the lab

You need Docker with Compose, OpenSSL, jq and Go 1.27. On a Mac, this makes a separate VM and leaves your
Docker setup alone:

```sh
colima start --profile giteon-lab --activate=false --ssh-config=false --cpus 4 --memory 6 --disk 40 \
  --port-forwarder grpc --mount "$PWD:w"   # grpc forwards UDP, which HTTP/3 needs
make lab-up
infra/scripts/lab.sh admin yourname        # prints a one-time password
```

Open <https://git.giteon.localhost:18443> for the forge and <https://giteon.localhost:18443> for Giteon. The certificate comes from a private authority in
`.lab/tls/ca.crt`, so a browser warns unless you trust it. `make lab-down` stops the lab and keeps its
data.

## Work on it

```sh
make check      # format, vet, unit and contract tests, scripts, Compose files, alert rules, secrets; needs Docker
make lab-test   # acceptance tests against the running lab, about 25 minutes
make lab-load   # how fast the lab is with many people and agents, about 20 minutes
```

`make check` also needs Node 20 or later, shellcheck and gitleaks. `make lab-test` needs git-lfs, age, jq,
rclone, Ansible and a curl with HTTP/3 (`brew install node shellcheck gitleaks git-lfs age jq rclone ansible curl`).

| Folder | Content |
|---|---|
| `cmd/giteond`, `internal/` | The control plane: signing in, the API, the pages, the way in for agents, and the contract checks |
| `api/`, `db/` | The description of the API, and the schema of Giteon's own database |
| `cmd/giteon-probe` | Checks an instance from another machine |
| `infra/` | Compose files, edge, database and monitoring setup, lab, backup and restore scripts, server playbooks |
| `infra/alert-mail/` | The Cloudflare Worker that turns alerts into email |
| `protocol/ghic/` | The wire contract with Hostile. `APPROVED` holds the digest the owner approved |
| `tests/` | Acceptance tests and tests of the alert rules |
| `docs/` | [Plan](docs/docket.md), [status](docs/status.md), [using agents](docs/agents.md), [decisions](docs/adr), [runbooks](docs/runbooks) |

[AGPL-3.0-or-later](LICENSE), except `protocol/`, which is [Apache-2.0](protocol/LICENSE). See
[ADR 0004](docs/adr/0004-license.md).
