# ADR 0006: Signing in, and who may see what

**2026-12-30. Accepted for the lab.** Work package GIT-020.

## Decision

Giteon has no passwords and no permissions of its own. Forgejo is its OAuth 2 provider (authorization code with
PKCE), and **every request asks Forgejo as the person who sent it**. Nothing remembers an earlier answer, so access
that is taken away is gone with the next request. A repository that somebody may not see gives the same answer as
one that doesn't exist.

- **No administrator's token anywhere.** An ordinary account, `giteon`, owns the registration with Forgejo. It has
  no repository, and nobody knows its password. Its token can only change its own settings. The registration is one of
  them, so the token is as valuable as the client's secret; giteond never gets it. `lab.sh up` makes all of that
  through Forgejo's own command and API. If the name is taken, set `GITEON_FORGE_ACCOUNT` to another.
- **A browser gets a random cookie**, for 14 days, that scripts and other hosts can't read.
- **The database alone is not enough** to act as somebody, also for a person who can change it. Forgejo's tokens in it
  are encrypted, sessions are found by a keyed hash, and both are bound to the person. The key is in a file.
- **Changes need a request from Giteon's own pages.** Go's `CrossOriginProtection` refuses the others, also those
  from the forge's host name.
- **Withdrawn consent, or a deleted account, shuts out every session** from the next request on. A later sign-in
  doesn't bring the old ones back: Forgejo's tokens name the consent they belong to.
- **A refusal by Forgejo deletes nothing here**, because it also refuses valid tokens when it can't read its own
  database.
- **Giteon's log names routes, not paths or people.** Error messages are fixed text.

## What Forgejo 15 does, and what follows

We tried each of these with the real one:

| Forgejo | So Giteon |
|---|---|
| counts the refresh tokens of a person and an application together. A sign-in in a second browser breaks the first one's | keeps one set of tokens per person, the one with the highest count. Requests at the same time share one refresh |
| asks for consent once and keeps the scopes of that first time. Later wishes are ignored without an error | asks at once for all that the plan needs: to read the account and organizations, and to write repositories and issues |
| asks for whatever scopes a link names, and anybody can send such a link | tells a person whose consent covers too little how to withdraw it |
| ends all tokens the moment consent is withdrawn | needs no check of its own |
| makes a new client secret whenever a registration changes | writes the new one and restarts giteond |
| spends about 60 ms on comparing a client's secret, also for nonsense from anybody | the edge limits those requests ([ADR 0002](0002-edge-transport.md)) |

Asking for all of it at once has a cost: giteond can write to all repositories of everybody who is signed in, although it
does so only for their agents ([ADR 0008](0008-agents.md)) and for following a repository. So whoever takes over a running
giteond can do that too, until people withdraw their consent.

## Limits

- Signing out of Giteon doesn't sign out of the forge. The page says so.
- If giteond or its database stops between Forgejo's answer and the moment it is stored, that person's sessions stop
  working within an hour, until they sign in again. The same can happen to one request that needs new tokens while
  the person signs in elsewhere; the next one works.
- One giteond at a time. A second one would sometimes use a refresh token that the first has used already.
- Programs can't use the API for a person. Agents have a way of their own ([ADR 0008](0008-agents.md)).
- From this version on, giteond refuses to start on a database that a newer one has changed. Going back needs the
  backup.

**After a break-in**, `lab.sh sign-out-everybody --yes` ends every session in Giteon and every token that Forgejo gave
to it, at once. It also helps against somebody with copies of the secrets: it replaces Giteon's account in the forge,
and every key that signs a token. Everybody then consents again. The keys that encrypt data and open the databases stay,
and so do passwords, SSH keys, personal tokens and sessions in the forge itself.

The tests are in `cmd/giteond` (with a forge that fails on command) and `tests/lab/signin_test.go` (with the real
one).
