# ADR 0001: Forgejo 15 LTS, PostgreSQL 18, and what we configure around

**2026-12-30. Accepted for the lab.** Work packages GIT-010 and GIT-012.

## Versions

`infra/images.lock` pins every image by digest.

- **Forgejo 15.0.15 LTS**, not 17.0.5. Support for 17 ends on 28 January 2027, for 15 on 15 July 2027.
  A database can move from 15 to a later version, never back.
  The cost: 15 has no Authorized Integrations, the feature the docket would use for short-lived machine
  credentials. That is for GIT-040. Until then no agent gets write access.
- **PostgreSQL 18.7**, the same as Hostile. Forgejo asks for 14 or later.

## Settings that differ from Forgejo's defaults

- **Proxy headers.** Images before version 16 believe `X-Forwarded-For` from any address. We trust the
  edge's fixed address only.
- **Secrets.** `app.ini` is rebuilt in memory at every start. The data volume holds no database
  password. It does hold Forgejo's own private keys, so backups are always encrypted.
- **Closed by default.** No registration, no anonymous view, private repositories by default, no
  Actions, no federation, no custom Git hooks, no tokens in URLs. Administrators need a second factor.
- **Passwords only on the web.** The API, the package registries and Git over HTTPS take tokens, not passwords, so
  there is one place where somebody can guess them, and the edge limits that ([ADR 0002](0002-edge-transport.md)).
  The cost: tokens and SSH keys can be added and deleted only on the web, not through the API.

## Protected branches

No single rule carries the protection. Every protected branch needs all of this:

1. No direct pushes, at least one approval, and stale approvals dismissed.
2. A merge allowlist without the people or agents who push, who also have write access at most. An owner or
   admin of the repository can simply change the rule: we saw an owner's ordinary token switch it off and
   push to `main`. So an agent never owns or administers a repository it pushes to.
3. `head_commit_id` in every merge request, so a merge can take only the commit that was reviewed.
   Giteon's own merge call must also check that the approval names that commit.
4. "Apply to administrators". Even then a site administrator can force a merge, so agents never get
   such an account.

`TestProtectedBranch` checks 1 to 3, and attempts to change the rule with write access.
