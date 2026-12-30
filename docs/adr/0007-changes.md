# ADR 0007: How Giteon notices changes

**2026-12-30. Proposed.** Work package GIT-021.

## Decision

Builds, agents and the website need to know when something changes in a repository. **A message from Forgejo is only a
hint.** Giteon then asks Forgejo for the current state, compares it with what it saw last, and writes down the difference.
It also looks every ten minutes without a hint. So a message that comes twice, in the wrong order or never makes no
difference, except for how long it takes.

The docket asked for an inbox and an outbox of messages, and a place for those that can't be handled. No message has to
be kept here, so there is no inbox. What can't be handled is a repository, and the API shows it as `stuck`. The outbox
comes with GIT-029, when Giteon has somebody to send messages to.

- **An administrator of the repository switches it on**, for each repository. That gives Giteon's own account the right
  to read it, and makes Forgejo send messages. Both are visible in the repository's settings, and can be ended there.
- **giteond has a token of its own for that**, which can only read, and only what was shared. It can't write anywhere.
- **Whoever wants to see the changes needs the right to read the code**, and Forgejo is asked each time, as for
  everything else.
- **Messages are signed**, with a secret for each repository. An unsigned or repeated one can't do more than make
  Giteon look. The edge doesn't let anybody send one from outside.
- **One look at a time for each repository.** If a message arrives during a look, another look follows. If a look takes
  longer than two minutes, its result is thrown away.
- **After a failure, Giteon tries again**, after ten seconds at first and once an hour in the end. After five failures
  the API says `stuck`, with the reason. After 30 days without an answer it forgets the repository.
- **Everybody who reads changes keeps a place in the list**, by the last answer's cursor. So nothing is missed after an
  outage of the reader either, for 90 days.

## What Forgejo 15 does

- It tries to deliver each message once. If nobody answers, the message is gone.
- `GET /repos/{owner}/{repo}/git/refs` returns all branches, tags and heads of pull requests in one answer, as they were
  at one moment. Lists in pages can miss one that moves in between.
- An empty repository answers that request with 404. So does the list of pull requests if they are switched off, as they
  are for mirrors.

## Limits

- Several changes of one branch between two looks count as one. The commits are all in Git.
- Giteon keeps track of branches, tags, and of whether a pull request is open, closed or merged. Comments, reviews and
  issues come when something needs them.
- Whoever may read the code also sees that a pull request with a certain number was opened, closed or merged, even if
  their team may not read pull requests. The title and everything else stay with Forgejo.
- The first look reads all pull requests, 50 at a time. If that takes longer than a minute, it fails. We haven't
  tried a repository of that size.
- If Giteon's account in the forge is replaced, as after `lab.sh sign-out-everybody`, or gets another name, an
  administrator has to follow each private repository again. The API shows `not_shared` until then.
- Users can point their own webhooks at giteond. It answers them as it answers anybody on the internet.

The tests are in `cmd/giteond/changes_test.go` (with a forge that loses, repeats and delays) and
`tests/lab/changes_test.go` (with the real one).
