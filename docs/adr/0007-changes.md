# ADR 0007: How Giteon notices changes

**2026-12-31. Accepted for the lab.** Work package GIT-021.

## Decision
Builds, agents and the website need to know when something changes in a repository. **A message from Forgejo is only a
hint.** Giteon then asks Forgejo for the current state, compares it with what it saw last, and writes down the
difference. It also looks every ten minutes without a hint. So a message that comes twice, in the wrong order or never
makes no difference, except for how long it takes.

The docket asked for an inbox and an outbox of messages, and a place for those that can't be handled. No message has to
be kept here, so there is no inbox. What can't be handled is a repository, and the API shows it as `stuck`. The outbox
comes with GIT-029, when Giteon has somebody to send messages to.

- **An administrator of the repository switches it on**, for each repository. That gives Giteon's own account the right
  to read it, and makes Forgejo send messages. Both are visible in the repository's settings, and can be ended there.
- **giteond has a token of its own for that**, which can only read repositories and their issues, and only what was shared. The forge counts the
  list of pull requests as issues. It can't write anywhere.
- **Whoever wants to see the changes needs the right to read the code**, and Forgejo is asked each time, as for
  everything else.
- **Messages are signed**, with a secret for each repository. An unsigned or repeated one can't do more than make
  Giteon look. The edge doesn't let anybody send one from outside.
- **One look at a time for each repository.** If a message arrives during a look, another look follows. If a look takes
  longer than two minutes, its result is thrown away.
- **After a failure, Giteon tries again**, after ten seconds at first and once an hour in the end. After five failures
  the API says `stuck`, with the reason. It forgets a repository that hasn't been shared with it for 30 days. A look
  during which giteond died is a failure too, and a message doesn't shorten the pause after it. Only an administrator
  of the repository can, by following it again.
- **A long text doesn't stop Giteon.** Anybody who may read a public repository can open a pull request with a text as
  long as they like, and what the forge says about a fork also contains the original. Giteon needs none of these texts,
  so it keeps 32 KiB of each while it reads. For a repository, it gives up after 1 GiB or ten seconds.
- **What still can't be read hides nothing else.** If a page of pull requests is too long even so, Giteon reads it again
  one by one and leaves out only the one that is too long. The API then says `late`, with the problem
  `pull_requests`, and Giteon tries again every hour. The same goes for a person's list of repositories, because
  anybody can share one with them.
- **Only four people at a time can read a long answer of the forge**, one of more than 64 KiB. Anybody else has to
  wait. Users decide how long some answers are, and could use up giteond's memory otherwise.
- **Everybody who reads changes keeps a place in the list**, by the last answer's cursor. So nothing is missed after an
  outage of the reader either, for 90 days. A cursor also names the list. If the database was restored or the repository
  was not followed for a while, Giteon refuses older cursors with `cursor_lost`, because it can't know what is missing.
- **Pull requests are compared by their number too.** Forgejo lists the last changed ones first, so usually Giteon reads
  only those. If the number of all doesn't fit, one was deleted, and it reads all of them. It also does that once a day,
  because an administrator can close one with an old date.

## What Forgejo 15 does

- It tries to deliver each message once. If nobody answers, the message is gone.
- `GET /repos/{owner}/{repo}/git/refs` returns all branches, tags and heads of pull requests in one answer, as they were
  at one moment. Lists in pages can miss one that moves in between.
- A repository without any ref answers that request with 404. One without a branch is `empty`, but can have tags. The
  list of pull requests is a 404 in both cases, and if pull requests are switched off, as they are for mirrors.
- Its JSON replaces what isn't UTF-8 in the name of a ref. Two such names can become the same.

## Limits

- Several changes of one branch between two looks count as one. The commits are all in Git.
- Giteon keeps track of branches, tags, and of whether a pull request is open, closed or merged. Comments, reviews and
  issues come when something needs them.
- Whoever may read the code also sees that a pull request with a certain number was opened, closed or merged, even if
  their team may not read pull requests. The title and everything else stay with Forgejo.
- The first look reads all pull requests, 50 at a time. In the lab that took 0.4 seconds for each 50, and Giteon stops
  after 40 seconds. So it can't follow the pull requests of a repository with more than about 4,000, only its branches
  and tags. We haven't tried one of that size.
- If Giteon's account in the forge is replaced, as after `lab.sh sign-out-everybody`, or gets another name, an
  administrator has to follow each repository again. The API shows `not_shared` until then for a private one. Giteon
  can still read a public one, but no messages, so it notices changes within ten minutes and shows `no_messages`.
- An answer of the forge may have 8 MiB. That is enough for some 28,000 branches, tags and pull requests in a
  repository. Beyond that the API shows `too_large`.
- giteond refuses messages of more than 1 MiB, such as one about a pull request with a very long text. It notices that
  change within ten minutes.
- Refs whose names aren't UTF-8 are left out.
- Users can point their own webhooks at giteond. It answers them as it answers anybody on the internet.

The tests are in `cmd/giteond/changes_test.go` (with a forge that loses, repeats and delays) and
`tests/lab/changes_test.go` (with the real one).
