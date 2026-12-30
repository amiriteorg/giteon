# ADR 0006: Signing in, and who may see what

**2026-12-30. Accepted for the lab.** Work package GIT-020.

## Decision

Giteon has no passwords and no permissions of its own. Forgejo is its OAuth 2 provider (authorization code with
PKCE), and **every request asks Forgejo as the person who sent it**. Nothing remembers an earlier answer, so access that is
taken away is gone with the next request. A repository that somebody may not see gives the same answer as one
that doesn't exist.

- **No administrator's token anywhere.** An ordinary account, `giteon`, owns the registration with Forgejo. It has no
  repository, its token can only change its own settings, and nobody knows its password. `lab.sh up` makes all of
  that through Forgejo's own command and API.
- **A browser gets a random cookie**, for 14 days, that scripts and other hosts can't read. The database holds
  only its hash.
- **Forgejo's tokens stay in giteond**, encrypted with a key from a file, and bound to the person. Whoever
  reads or changes the database alone can't use them.
- **Changes need a request from Giteon's own pages.** Go's `CrossOriginProtection` refuses the others, also those from
  the forge's host name.
- **Withdrawn consent, or a deleted account, ends every session** with the next request. A later sign-in doesn't bring
  the old ones back: Forgejo's access token names the consent it belongs to.
- **The log names routes, not paths or people.** Error messages are fixed text.

## What Forgejo 15 does, and what follows

We tried each of these with the real one:

| Forgejo | So Giteon |
|---|---|
| counts the refresh tokens of a person and an application together. A sign-in in a second browser breaks the first one's | keeps one set of tokens per person, and one request at a time replaces them |
| asks for consent once and keeps the scopes of that first time. Later wishes are ignored without an error | asks at once for all that the plan needs: to read the account and organizations, and to write repositories and issues |
| ends all tokens the moment consent is withdrawn | needs no check of its own |
| makes a new client secret whenever a registration changes | writes the new one and restarts giteond |

The second one has a cost: giteond could already write to the repositories of everybody who is signed in, although it
only reads so far. So whoever takes over a running giteond can do that too, until people withdraw their consent.

## Limits

- Signing out of Giteon doesn't sign out of the forge. The page says so.
- If giteond dies between Forgejo's answer and its own database, that person has to sign in again.
- Programs and agents can't use the API yet. That is GIT-040.
- An older giteond refuses to start on a database that a newer one has changed. Going back needs the backup.

To sign everybody out, delete `giteon_token_key` from the secrets and run `lab.sh up`.

The tests are in `cmd/giteond` (with a forge that fails on command) and `tests/lab/signin_test.go` (with the real one).
