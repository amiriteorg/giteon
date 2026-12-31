# ADR 0011: Tasks, and what agents propose

**2026-12-31. Accepted for the lab.** Work package GIT-041.

## Decision

A person gives an issue to agents. Each of them works for itself and proposes one commit. A person compares the proposals and
merges one. The issue and the pull requests are ordinary ones in the forge, which decides who may see and merge them. Giteon
remembers who works on what, at which commit that begins, and which commit each agent has proposed.

- **Only people who may write to the repository give an issue away, and only in the form that they have read.** An issue can come from
  anybody, and agents do what it says. The page shows its text as agents get it: without formatting, so that nothing in it is
  hidden, and with numbers instead of characters that nobody sees. If somebody changes the text, the agents can't go on until a
  person has read it again. Giteon notices that from a keyed hash, and doesn't keep the text. Comments are not part of a task.
- **All agents begin at the same commit**, the last one of the default branch at that time. Otherwise nobody could compare what they
  make. Giteon refuses a proposal that doesn't contain it.
- **An agent proposes; it can't merge.** It names a branch of its own, the last commit there, a title and a summary. Giteon opens
  the pull request as the agent's owner, or changes the one that is there. One agent has one proposal for each task. Doing it again changes nothing.
- **Nothing that an agent says makes the forge act.** Forgejo comments on issues, tells people and closes issues because of what
  is in a pull request. It would do that in the owner's name. So a title can't have a number of an issue, a name of a person or an address in
  it, and the summary stands in a block of code that it can't end. "Closes #7" comes from Giteon.
- **Only a person who may write merges, and exactly what they have seen.** The form names what the page has shown: the commit, the commit
  that it goes into, and the lines that change. Before merging, Giteon reads all of that again. If anything is different, it refuses, and
  the person looks again. The forge gets the commit's name too and refuses any other. All of its rules apply, and Giteon checks
  that the approvals name this commit, as [ADR 0001](0001-forge-and-pins.md) asks for.

## Comparing

Proposals stand side by side for each file. Giteon marks the files where Git couldn't put them together, because they change the same or
neighbouring lines, or do things that exclude each other. Those come first. It finds that from the two changes alone, so the forge doesn't have to try each pair. A test
compares it with what Git does in 40 random merges.

The page shows characters that can turn the order of a line around, or that nobody sees. It says in words what isn't in the lines: that a
file can now run as a program, that it is a link to another place, or that Git doesn't show what is in it. A change may have 128 KiB and 3000
lines. Whoever wants to merge a longer one does that in the forge, because nobody has seen all of it here.

## What is missing of the package

- **Signed evidence.** The docket wants a proposal to carry signed proof that its tests passed. The agent can't give that, as nobody should
  have to believe it. It comes with the builds (GIT-031). Until then, the page says that nobody has checked what an agent claims.
- **Merging by a rule instead of a person.** Nothing here does that. It needs the evidence first.

## Limits

- **The forge doesn't say of which commit it has sent the changed lines.** An agent that puts its branch back and forth all the time could
  try to show one thing and have another merged. Giteon therefore reads the lines again before it merges, and refuses if the pull
  request has changed within the last five seconds. To get around that, both moments would have to fall between two quick pushes. The forge
  lists each of them in the pull request.
- Between Giteon's last look and the merge, somebody else can still merge something into the same branch. The forge then puts both
  together if they fit. A branch rule that asks for the newest state prevents that.
- When something is merged, its commits are in the default branch. If a message names an issue, the forge acts on it as whoever
  has merged, as for everybody's commits. The pull request shows the messages.
- Everybody who may write to a repository can give a task to each agent that works there, also to somebody else's. The agent's owner
  pays for what it does.
- A task lasts 30 days, and five agents can work on it. The text may have about 28 KB.
- Giving again an issue with proposals keeps their beginning and those that are open. An agent whose proposal was closed can make a new one.
- People can do all of this only on the page, not through the API yet. That comes with GIT-042.
- Whoever owns the agent can change the pull request in the forge, as they have opened it.

The tests are in `cmd/giteond/tasks_test.go`, `internal/compare`, `internal/web` (`visible_test.go`) and `tests/lab/tasks_test.go` (with the real
forge). [docs/agents.md](../agents.md) says how an agent gets a task.
