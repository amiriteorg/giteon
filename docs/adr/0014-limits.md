# ADR 0014: Limits for agents

**2027-01-01. Accepted for the lab.** Second part of work package GIT-043.

## Decision

A program can run in a circle all night. It should stop at a limit that somebody has chosen, and not when the disk is full.

| For one agent | Limit | After that |
|---|---|---|
| Changes in one repository and one day | 1000 | Pushes and new proposals are refused until midnight UTC |
| What it pushes to one repository in one day | 10 GiB | The same. A push that is under way ends |
| Calls of the API and the tools in one minute | 600 | `too_many` until the next minute |

- **A change** is a branch that a push makes, moves or deletes, or a commit that the agent proposes, together with its title and text. Another title or text for the same
  commit is one too. Each adds to [the record](0013-record.md), which nobody can shorten. So this also limits how fast one agent can make that longer.
- **What counts is what the agent has sent**, not what the forge kept of it. Otherwise it could send the same gigabyte again and again, as long as the forge refuses it.
  Giteon counts before it asks the forge. Without the count, nothing is pushed.
- **Git says why, before it sends anything.** It asks for the list of branches first, and gets the reason there. If the limit comes in between, the reason is next
  to each branch. The answer is 403 and not 429, because newer versions of Git try a 429 again, or only say that they would have to wait for too long.
- **A new access is no new day.** The count is for the agent and the repository, and stays when somebody lets the agent in again.
- **Those who may write to the repository can see what an agent has done there today**, in the API. Whoever let it in and its owner also see it on the page with
  their agents, and the agent sees its own. For people who may only read it's hidden, as the record is.

The numbers are the same for all, and they are in the program. Nobody has needed others yet. Once somebody does, an administrator of the repository should be able to choose
lower ones when they let an agent in.

Before this, there were limits already: 1 GiB for a push, 20 transfers at the same time for all agents of a person
([ADR 0010](0010-speed.md)), 1000 leases and five agents for a task.

## Limits of this

- **If a push ends on its way, Git doesn't show the reason.** It only says `RPC failed; HTTP 403`. The next push says why before it sends anything.
- **Fetching has no limit for a day**, only for how many go on at the same time. It costs the forge time, but leaves nothing behind.
- Several pushes at the same time can together be above the 10 GiB, for about ten seconds. Then Giteon adds them up and ends them. With 20 transfers, that is as much
  as comes in over the line in that time.
- A push that goes on over midnight counts for both days: what comes after midnight is for the new one. Until then, it may have as much as was left when it began.
- A refused push doesn't count, but Git sends it to the end. It uses the line and not the disk. If it was to delete branches, Giteon has asked the forge where each of them
  is. As long as something is left for the day, an agent can repeat that, as it can repeat a fetch.
- The calls of a minute are counted in memory. After a restart, they begin anew. A call for Git isn't one of them, because the limit of transfers is there for that.
- A person with 50 agents has 50 times as much. Someone who should have less gets no agents.
- What the forge itself allows is a question for the forge: it has limits for a repository's size that Giteon doesn't set.

The tests are in `cmd/giteond/limits_test.go`.
