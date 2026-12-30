# Giteon

`docs/docket.md` is the plan. `docs/status.md` says what is done and what proves it. Work on one
package (GIT-nnn) at a time.

## Commands

- `make check` before every commit. It needs a running Docker.
- `make lab-up`, then `make lab-test`, for anything under `infra/`, `tests/lab/` or `cmd/giteond`.
- `make ghic-lock` after a change to `protocol/ghic/v1alpha1/`.

## Rules

- This repository is for development only. Deploying, DNS, buying anything, touching a real server or
  importing a private repository each need the owner's approval, every time.
- Forgejo is the authority for repositories and access. Never write to its database. Ask it for the
  current permission on every request; a cached answer is not permission.
- `protocol/ghic/v1alpha1/` is approved and must stay byte-identical to the copy in Hostile. Change
  `protocol/ghic/APPROVED` only when the owner has approved the new digest, and tell Hostile first.
- This repository is public. Vulnerabilities in other software that are not public yet, and the state of real
  servers, stay out of files, commit messages, issues and pull requests.
- Every image is pinned by digest in `infra/images.lock`. Forgejo cannot be downgraded: back up first.
- Secrets live in files under `.lab/` or in a secret manager. Never in Git, arguments, URLs or logs.
- A test that something is refused needs a control that shows the same thing allowed, and has to check
  the reason.
- Changes to access control, CI isolation, transport, recovery or the contract need a reviewer who did
  not write them.
- No agent gets a site administrator account, or owns or administers a repository it pushes to: both can
  get around branch protection.

## Known traps

- Protected branches need the merge allowlist, and every merge must send `head_commit_id` (ADR 0001).
- Traefik limits a whole request to 60 seconds unless told otherwise (ADR 0002).
- `set -e` does not apply inside `$(...)` in bash. Chain steps with `&&`.
- The lab VM mounts only this repository, so files for containers must be inside it. It can miss a path that was
  deleted and made again for a second, so use a new folder each time.
