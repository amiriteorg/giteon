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
- **When the memory runs out, a push fails and not the forge.** Each push needs about 40 MB, and Linux ends the process that has the most.
  That was Forgejo itself, with everybody's work. A lower limit for the number of processes doesn't help: Forgejo also ends when it can't
  start a thread. So every process except its server now asks to be ended first ([bashenv](../../infra/config/forgejo/memory/bashenv)). The test
  sends 100 pushes over SSH in the same moment to the lab, where the forge has 3 GB. In six runs, 2 to 30 were accepted, and the forge went on.
  Before, with 2 GB, it ended and none was accepted.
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
- **Pages wait in line too.** 16 pages about repositories are put together at once. A free place goes to whoever has the fewest of them, and then to
  whoever came first. Before, it went to anybody, and some were refused after two seconds because others were luckier.

## What is remembered, and what isn't

Forgejo decides at every request who may see what, as before. Only then does Giteon look into its memory, and only for a commit
or a pull request that the forge has just named to this person. The key contains the time of the last change. The forge
counts in seconds, so what has changed within the last minute counts for five seconds only. The rest counts for ten minutes, because the number
of changed lines also depends on the branch that a pull request is for.

## Results

The version before and this one are still being compared. The numbers follow here.

## Limits

- Pushes that go straight to the forge, past Giteon, don't wait in line. More than fit into its memory fail. A push that is ended can still have
  arrived. If it was ended in its last hook, Git has the branch and the forge doesn't show it. The same push again says that everything is up to
  date and changes nothing; the next commit on the branch does. That was so before, and is rarer now, because this hook is ended later than the others.
- Starting Git takes 0.4 ms longer, because it asks to be ended first.
- More agents than the processors can serve get slower and don't fail, up to the limits above, if they go through Giteon. A push costs the forge
  about 200 ms of processor time, nearly all of it in its hooks, so a machine with 4 processors does about 16 in a second.
- 220 transfers of one person, 150 from one address, and on a server 200 connections from one address. More are refused with 429. Git gives up
  then, unless it is version 2.54 or later and `http.maxRetries` is set.
- A client that isn't Git can add a byte to its push that means nothing, and then the forge begins before it is its turn. It gets no other
  access that way, and at most 20 pushes at once.
- A client that has gone away while it waited can keep its place in line for up to five minutes, because Giteon reads nothing from
  those who wait. What it wanted isn't done.
- While agents work without a pause on all processors, a repository's page takes longer. Nothing gives people
  priority over agents yet.
- All of this is one machine. Spreading the forge over several was not tried.
