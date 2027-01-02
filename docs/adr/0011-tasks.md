# ADR 0011: Tasks, and what agents propose

**2026-12-31. Accepted for the lab.** Work package GIT-041.

## Decision

A person gives an issue to agents. Each of them works for itself and proposes one commit. A person compares the proposals and
merges one. The issue and the pull requests are ordinary ones in the forge, which decides who may see and merge them. Giteon
remembers who works on what, at which commit that begins, and which commit each agent has proposed.

- **Only people who may write to the repository give an issue away, and only in the form that they have read.** An issue can come from
  anybody, and agents do what it says. The form shows its text as agents get it: without formatting, so that nothing in it is
  hidden, and with numbers instead of characters that nobody sees. Above, the page can have the same text with formatting. If somebody changes the text, the agents can't go on until a
  person has read it again. Giteon notices that from a keyed hash, and doesn't keep the text. Comments are not part of a task.
- **All agents begin at the same commit**, the last one of the default branch at that time. Otherwise nobody could compare what they
  make. Giteon refuses a proposal that doesn't contain it.
- **An agent proposes; it can't merge.** It names a branch of its own, the last commit there, a title and a summary. Giteon opens
  the pull request as the agent's owner, or changes the one that is there. One agent has one proposal for each task. Doing it again changes
  nothing. While one call is at work, others for the same agent and task are refused, because the forge would open a pull request for each.
  If the forge doesn't answer, it may still be at work, so that lasts until a minute after the call began. A call goes on if the agent hangs up,
  and the agent gets the answer when it asks again.
- **There is no open pull request from a task that its page doesn't mention**, except in rare cases under Limits. The forge can open one and not say so, for instance if it counts the
  lines of a large change for too long. Before Giteon asks the forge for one, it writes down for which commit, and which pull request is the last one
  so far. From then on, the page says that the agent is proposing something, or that Giteon doesn't know how that ended. Giteon looks for it when
  the agent proposes something valid again, as long as the task is open and the issue has the same text, and when somebody gives the issue again. It goes through all that are newer, open or not, and
  knows the one by who has opened it and by the first sentence of its text. For that, the forge doesn't have to count anything. Somebody may have
  changed the text, so if Giteon doesn't find it like that, it asks for the branch of each open one by the agent's owner. It leaves out those that it
  knows as proposals already, whatever their text says. What it finds appears as a proposal of the commit that the agent had named, and not of what it has pushed since
  then. If it has been closed meanwhile, somebody has decided, as with any other proposal.
- **Nobody can take back what the forge has been asked for.** So if somebody takes the agent off in this moment, its proposal appears all the same, as
  if it had been quicker, and the beginning of the task stays. A call that hasn't come that far yet proposes nothing any more.
- **A branch is for one task.** For the same target, the forge has one open pull request for a branch. With two tasks on it, the page of one
  would show what belongs to the other, and merging would close one issue and leave the other open.
- **Nothing that an agent says in a proposal makes the forge act.** Forgejo comments on issues, tells people and closes issues because of what
  is in a pull request, and writes the title and the name of the branch into the message of the merge. So a title can't have a number of an
  issue, a name of a person or an address in it, the branch only has letters, digits and `. _ / -`, and the summary stands in a block of code
  that it can't end. "Closes #7" comes from Giteon. The messages of its commits are another matter, see the limits.
- **Only a person who may write merges, and exactly what they have seen.** The form names what the page has shown: the commit, the commit
  that it goes into, how the repository merges, the title, the text, and the lines that change. Before merging, Giteon reads all of that again. If anything is different, it refuses, and
  the person looks again. The forge gets the commit's name too and refuses any other. All of its rules apply, and Giteon checks
  that the approvals name this commit, as [ADR 0001](0001-forge-and-pins.md) asks for.

## When a person can merge on the page

Merging has to do exactly what the lines on the page say. That isn't so for every pull request, so there is no form if one of these is missing.
The page then says why, and people can still merge in the forge.

- **The forge is done with the last push.** It moves the branch at once, but makes the lines from two copies of its own that it updates later:
  the last commit, and the commit where the work begins. Whoever pushes a lot can make that take long. So Giteon asks for both before it reads the
  lines and again afterwards. The first has to be the last commit of the branch each time. Giteon finds out by itself what the second has to be,
  from the commits.
- **The history is simple.** If there are merges in the work, Git can find several commits where it begins. The forge compares with one of them,
  and merging uses all. So an agent could bring in somebody's fix, undo it in the same merge, and take it back from the main branch, while the
  page only shows a harmless line. There must be no merge in the work, or the target has to be part of it already.
- **Nothing gets lost in rebasing.** If the repository merges like that, both have to be true. Git leaves out merges, and commits that the target
  already has. An agent could make such a commit and then undo it.
- **Everything is there to see.** A change may have 128 KiB and 3000 lines beside others, or 512 KiB and 6000 lines on [its own page](0009-look.md), and no file that Git shows without its contents, as a picture. Such
  a file may be deleted. Giteon has to understand each line of the change, and it must have as many files as the forge has counted, and as many lines more or
  less. It can't compare the added and the removed lines one by one: the forge counts them with another algorithm than it writes them, and they
  differed in 44 of 300 random changes.
- **Everything that the forge acts on is there to see.** When somebody merges a pull request, the forge acts on its text and on what people say about
  it, and can close any issue that is named there. The page of the issue doesn't show that. So if the text isn't one that Giteon writes, or if somebody
  has said something, people merge on the proposal's own page, which shows it. Giteon doesn't keep the summary and the beginning that are in the text, so it
  can't tell if somebody changes these two. They stand where the forge does nothing with them.
- **The own page has to show all of it**: the text, 50 commits and the last 100 comments and reviews at most, each with 32 KB at most. Of comments on
  single lines, it says how many there are, and leads to where they are. If any of this changes after somebody has loaded the page, they have to look again.
- **The messages of the commits count too**, as soon as they are in the default branch, unless the repository makes one commit of all. Beside the button, the page of the issue shows the first line of each, and leads to
  the rest.

## Comparing

Proposals that begin at the same commit stand side by side for each file. The others come below, by themselves. Giteon marks the files where
Git couldn't put them together, because they change the same or neighbouring lines, end up under the same name, or do things that exclude each
other. Those come first. It finds that from the changes alone, so the forge doesn't have to try each pair. Tests compare it with what Git does,
in 40 random merges and for names.

The page shows characters that can turn the order of a line around, that nobody sees, or that look like a space. In what people write, it leaves
the spaces that French and Japanese need. It says in words what isn't in the lines: that a file can now run as a program, that it is a
link to another place, or that Git doesn't show what is in it.

## What is missing of the package

- **Signed evidence.** The docket wants a proposal to carry signed proof that its tests passed. The agent can't give that, as nobody should
  have to believe it. It comes with the builds (GIT-031). Until then, the page says that nobody has checked what an agent claims.
- **Merging by a rule instead of a person.** Nothing here does that. It needs the evidence first.

## Limits

- **The forge doesn't say of which commit it has sent the changed lines.** Giteon asks for that right before and right afterwards. An agent would have to
  change its branch and change it back in between, and the forge would have to be done with both by then. It would need that once when the page is
  loaded and once more when somebody merges, and before the second time nothing may have changed for five seconds. The forge lists each push in
  the pull request.
- Between Giteon's last look and the merge, somebody else can still merge something into the same branch. The forge then puts both
  together if they fit. A branch rule that asks for the newest state prevents that. In these milliseconds, an agent could also change the
  title and what it says, and somebody could add a comment, but nothing else.
- When something is merged, its commits are in the default branch. If a message names an issue, the forge acts on it as whoever
  has merged, as for everybody's commits. Both pages mark the commits whose message says more than its first line, and lead to all of it.
- Somebody can change a comment on a single line, and Giteon doesn't notice. It only knows how many there are.
- Everybody who may write to a repository can give a task to each agent that works there, also to somebody else's. The agent's owner
  pays for what it does.
- If the main branch has given a file another name, Git puts the change into the file with the new name. The page shows the name from where the
  work began, and says that the branch has changed since.
- Of a file that Git LFS keeps elsewhere, the page shows only what is in Git: a hash and the size.
- If the forge makes the message of a merge from the text of the pull request, what the agent says about its work gets into it. That is a
  setting of the repository.
- If a person has already opened a pull request from the agent's branch, the agent's proposal takes it over, with another title and text. That
  can be somebody who may only read. They can still change both, and close it. The page then shows the new title, and nobody can merge what they
  haven't seen.
- Giteon may not be sure whether the forge has opened a pull request: if there are more than 500 newer ones, if the forge says too much about one of
  the last, or if the agent's owner has opened some that Giteon doesn't know, and the forge needs more than three seconds to count the lines in all of them. The page goes
  on saying so, and the task keeps its beginning, until the agent proposes something again, or until Giteon can be sure when somebody gives the issue
  again. If there was one after all, and somebody has changed the branch that it goes into, the page may then only have the new one.
- If somebody changes the text of a pull request that Giteon doesn't know yet, and also closes it or gives its branch another name, Giteon doesn't
  recognize it. The page doesn't mention it then, and the agent can open another one, although a person may have decided.
- Whoever writes the first sentence of another agent into a pull request that Giteon doesn't know yet can make it appear as the proposal of that agent.
  Nobody can merge it on the page, as it isn't at the commit that the agent has named. If somebody then gives the issue of the agent
  that it really belongs to again, the page of that issue doesn't mention it until the agent proposes again. If somebody has closed it by then, the agent
  can open another one.
- If somebody closes a proposal, gives the issue again, and then opens the proposal again in the forge, the page doesn't mention it. On its own
  page, it is a pull request like those of people, and the record only says who has merged it.
- While Giteon doesn't know whether an agent has proposed a pull request, nobody can merge it on its page either.
- An organization can let somebody write who may not see pull requests. If they give an issue again, a proposal that somebody has closed
  stays on the page until somebody gives the issue who may see it.
- If a picture becomes a link, and the forge's answer ended exactly between the two without any error, the page would only say that the picture is gone.
  A reviewer found no way to get such an answer.
- A change whose last line looks like a message of the forge about an error has no form.
- The flags of England, Scotland and Wales appear as a black one with numbers, because their characters can also hide a text.
- If one proposal renames a folder and another puts a file into it, Git may not put them together, and the page doesn't say so.
- Letters of languages that are written from right to left can still turn the order of a line around.
- A task lasts 30 days, and five agents can work on it. Those that have proposed something count until somebody decides about that. There can be
  more for a while, if some were taken off while they proposed something. The text may have about 28 KB.
- While an issue is closed, its agents can't go on. If somebody who may write closes it in Giteon, its task has ended, also
  if the forge doesn't answer then, because it may have closed it. If it is closed in the
  forge, or by merging, Giteon ends nothing. Then whoever has opened the issue can open it again, also if they may only read, and the agents go on
  with the text that somebody has given to them, until the 30 days are over or somebody ends it.
- Giving again an issue with proposals keeps their beginning and those that are open. An agent whose proposal was closed can make a new one.
- People can do all of this only on the page. A program that gives tasks or merges in a person's name would be what [ADR 0008](0008-agents.md) avoids.
- Whoever owns the agent can change the pull request in the forge, as they have opened it.

The tests are in `cmd/giteond/tasks_test.go`, `internal/compare`, `internal/web` (`visible_test.go`) and `tests/lab`: `tasks_test.go` and `proposals_test.go` (with the real
forge). [docs/agents.md](../agents.md) says how an agent gets a task.
