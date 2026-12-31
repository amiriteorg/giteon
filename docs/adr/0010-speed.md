# ADR 0010: Speed with many agents

**2026-12-31. Accepted for the lab.** Work package GIT-044, which the owner added.

## The question

Many agents push many small changes at the same time, and people want to see them in the meantime. `make lab-load` does
that: 40 agents in 10 repositories, 50 agents of one person that start in the same moment, 50 people who open pages, and a repository
with 2,000 pushes behind it. Whatever also goes without Giteon is done directly at the forge in turns, to see what Giteon adds.

It showed faults more than slowness. With 40 agents, one push in ten failed.

## Decision

**The forge** (settings in `compose.yaml`, which say why):

- **4096 processes instead of 512.** Each push starts Git, and Forgejo's program three times for its hooks. At the limit, pushes failed, or
  arrived and Forgejo didn't notice them.
- **30 connections to the database stay open instead of 2.** That is all that Forgejo opens. The others began anew each time, 109,000 in one run.
- **Forgejo cleans up its memory later.** That was a third of the time of its hooks.
- **Git tidies up a repository after 1000 loose objects instead of 6700.**

**Giteon:**

- **It keeps up to 100 connections to the forge.** Go keeps two. With many people, the machine ran out of ports.
- **Pushes take turns**, as many at once as there are processors. Twice as many made no push faster, but pages slower. All of a push except its last byte goes on to the forge at once, and that byte waits for
  the turn. So a slow line keeps nobody waiting. The next turn goes to another person each time, and lasts ten
  seconds at most, so a large push doesn't stop the small ones.
- **Transfers wait in line.** All agents of a person can have 20 at the same time. More were refused before, and Git gives up
  then. Now 200 more wait, for up to five minutes. Giteon checks the access again when it is their turn.
- **At the edge, transfers have a limit of their own**: 150 at once from one address. Before, 100 waiting agents would have kept their
  owner from opening a page.
- **A page doesn't make the forge compare what it has compared already.** Giteon asks for the titles of the pull requests first,
  and for what each contains only if it has changed since the last time. It remembers the commits of the default branch by their id.
- **Nor does a push.** Giteon looks at a repository after each one ([ADR 0007](0007-changes.md)), and the forge compared all open pull requests for
  that. Now Giteon reads a list without what they contain. The forge counts that list as issues, so the token of Giteon's own account
  may now read issues too, in the repositories that were shared with it. It can still write nothing.

## What is remembered, and what isn't

Forgejo decides at every request who may see what, as before. Only then does Giteon look into its memory, and only for a commit
or a pull request that the forge has just named to this person. The key contains the time of the last change. The forge
counts in seconds, so what has changed within the last minute counts for five seconds only. The rest counts for ten minutes, because the number
of changed lines also depends on the branch that a pull request is for.

## Results

RESULTS

## Limits

- More agents than the processors can serve get slower and don't fail, up to the limits above. A push costs the forge
  about 200 ms of processor time, nearly all of it in its hooks, so a machine with 4 processors does about 16 in a second.
- 220 transfers of one person, 150 from one address, and on a server 200 connections from one address. More are refused with 429. Git gives up
  then, unless it is version 2.54 or later and `http.maxRetries` is set.
- A client that isn't Git can add a byte to its push that means nothing, and then the forge begins before it is its turn. It gets no other
  access that way, and at most 20 pushes at once.
- While agents work without a pause on all processors, a repository's page takes longer. Nothing gives people
  priority over agents yet.
- All of this is one machine. Spreading the forge over several was not tried.
