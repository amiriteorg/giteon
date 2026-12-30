<img src="assets/icon.svg" width="64" height="64" alt="">

# Giteon

A Git-compatible software forge that people and coding agents share. It runs on
[Forgejo](https://forgejo.org) and adds a control plane, an HTTP/3 edge, and a contract for isolated
builds on Hostile.

**This is in development, and nobody can register yet.** The lab runs a private forge on your machine:
repositories, Git over HTTPS and SSH, LFS, reviewed merges, tested backups, and monitoring with alerts. The
same setup [installs on a server](docs/runbooks/server.md). There is no Giteon web interface, command line, CI
runner, agent access or federation yet. [docs/status.md](docs/status.md) says what is done and how it was
checked.

## Run the lab

You need Docker with Compose, OpenSSL and Go 1.27. On a Mac, this makes a separate VM and leaves your
Docker setup alone:

```sh
colima start --profile giteon-lab --activate=false --ssh-config=false --cpus 4 --memory 6 --disk 40 \
  --port-forwarder grpc --mount "$PWD:w"   # grpc forwards UDP, which HTTP/3 needs
make lab-up
infra/scripts/lab.sh admin yourname        # prints a one-time password
```

Open <https://git.giteon.localhost:18443>. The certificate comes from a private authority in
`.lab/tls/ca.crt`, so a browser warns unless you trust it. `make lab-down` stops the lab and keeps its
data.

## Work on it

```sh
make check      # format, vet, unit and contract tests, scripts, Compose files, alert rules, secrets
make lab-test   # acceptance tests against the running lab, about 14 minutes
```

`make check` also needs Node 20 or later, shellcheck and gitleaks. `make lab-test` needs git-lfs, age, jq,
rclone, Ansible and a curl with HTTP/3 (`brew install node shellcheck gitleaks git-lfs age jq rclone ansible curl`).

| Folder | Content |
|---|---|
| `cmd/giteond`, `internal/` | The control plane. So far: health, readiness and the contract checks |
| `cmd/giteon-probe` | Checks an instance from another machine |
| `infra/` | Compose files, edge, database and monitoring setup, lab, backup and restore scripts, server playbooks |
| `infra/alert-mail/` | The Cloudflare Worker that turns alerts into email |
| `protocol/ghic/` | The wire contract with Hostile. `APPROVED` holds the digest the owner approved |
| `tests/` | Acceptance tests and tests of the alert rules |
| `docs/` | [Plan](docs/docket.md), [status](docs/status.md), [decisions](docs/adr), [runbooks](docs/runbooks) |

[AGPL-3.0-or-later](LICENSE), except `protocol/`, which is [Apache-2.0](protocol/LICENSE). See
[ADR 0004](docs/adr/0004-license.md).
