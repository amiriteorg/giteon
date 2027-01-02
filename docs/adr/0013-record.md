# ADR 0013: A record of what happened

**2027-01-01. Accepted for the lab.** First part of work package GIT-043.

## Decision

The forge only knows people. If an agent pushes or proposes something, the forge names its owner. So Giteon itself writes down which agent did
what, and which person let it in, gave it the issue and merged the result. That is the record. [Its guide](../record.md) lists what is in it.

- **Nothing happens without its entry.** What Giteon changes in its own database, it changes in the same transaction that writes the entry. What
  happens in the forge has an entry before Giteon asks for it, and another after the answer, with the number of the first. If the first one can't be written, Giteon doesn't ask.
  If the second one is missing, Giteon hasn't heard how it ended, and the page says exactly that. So a crash or a forge that doesn't answer
  never looks like a success or a failure.
- **A later change shows.** Each entry has a number without gaps and the SHA-256 of the one before. Whoever has kept a copy, or only its last
  number and hash, can tell whether anything before it was changed, removed or inserted. A few lines of Python in the guide do that without
  Giteon.
- **An entry has no text and no name of a person**, only the forge's numbers, commits, branches and the names of agents. A title can be
  secret later, and a person can want their name to go. Nobody could take it out of the record again. The page gets the names from the forge, when somebody opens it. There
  is one exception: an agent can choose any name for a branch after `agents/<its name>/`.
- **Who may see an issue sees what happened with it.** For most of them, it is in the issue, its pull requests and its commits already. Somebody who may see
  issues and no pull requests doesn't see it on the page ([ADR 0009](0009-look.md)). The whole record also says which agents work there, for
  whom and until when, and who has proposed and merged which commit. So only those who may write to the repository get a copy of it. Nothing is
  missing in that, also if they may not see pull requests.
- **The forge's answer to a push counts**, not that the agent has sent it. Giteon reads from Git's report which branches the forge took. So it refuses a push that
  doesn't ask for the report, or asks for it in a way that Git could read differently, or that names a branch twice: then Git can change it and say that it didn't. It reads the answer to its end as soon as it comes, also if the agent
  hangs up, sends more than a push, or takes its time with the answer.
- **A push that stops in the middle has an end too.** The forge works on what comes, and an agent can send all that Git needs and then a byte too much, so that the
  request never ends. So if an agent stops or its access ends, Giteon keeps back the last byte, ends the request to the forge, and writes down what that says. Git changes
  nothing if its last byte is missing.
- **When an access ends, the forge has five seconds** to say how a push ended that it is working on. The agent can't send anything in that time. But what it had sent
  completely before can still get done. Otherwise an agent could choose a push without an end, because it knows when its access is over. After these seconds, Giteon breaks off.
  If the repository gets another name, it breaks off at once, because the forge looks up the name once more at the end. But it only looks for that every ten seconds, and not
  any more when the access has ended too.
- **An agent can't hide what it deletes.** Git deletes a branch wherever it is if the client names a last commit that Git doesn't have. So Giteon asks the forge first,
  and refuses a deletion that names another one. Then it looks at the access again, because that can take a while. A push that was refused before that stays refused.

## Instead of

- **The log.** It is for whoever runs Giteon, it goes after some days, and nobody else can read it.
- **Signing each entry.** Then a copy would prove that it comes from this Giteon. But the key would be on the same server as the database, so whoever
  can change one could also use the other. A signature makes sense for what a builder has tested, and that comes with GIT-031.
- **Comments in the forge.** People and agents can change those, and the forge would name one account for all of them.
- **One chain for all repositories.** It would order everything, but a copy for one repository would have gaps, and nobody could check it
  alone.

## Limits

- **Giteon's administrator can write a new record** that fits together. Only somebody who has kept a hash from before can notice it.
  The daily backup has all of the record, and the server can't change the copy that is elsewhere ([ADR 0003](0003-backup-format.md)). But nothing compares the two
  by itself yet.
- The database refuses to change or delete an entry. That is against mistakes only, as an administrator can switch it off.
- A merge, an approval or a push that a person makes in the forge itself isn't here.
- Pushes that Giteon has refused are only in its log. Nothing has happened then.
- If an access runs out by itself, there is no entry. The one that began it says until when it was.
- Entries stay when the repository or a person is deleted in the forge. Then their numbers don't lead to anything any more.
- An agent can make the record longer with every push. One entry has up to some 200 kilobytes if it is about very many branches. [ADR 0014](0014-limits.md) limits how many an agent can make in a day.
- If the forge needs more than five seconds after the access of an agent has ended, or the repository gets another name meanwhile, nobody knows how the push ended, and the page
  says so. An agent can bring that about with a push that takes long and comes just before its access is over.
- A push with a byte too much can wait for its end until the access is over. Until then, the page says that Giteon hasn't heard how it ended, although the branch may have changed.
- The page of an issue shows the last 50 entries. An agent that pushes often pushes older ones off it. The copy has all.
- A copy needs memory for as long as its reader takes, so there are 16 at most at the same time, and two for a person. Eight people who read very slowly can keep others waiting.
- While the record of a repository gets an entry, others for the same repository wait. On a machine with 4 processors, 40 that wrote at once
  had some 2200 entries a second together.

## Measured

On a virtual machine with 4 processors, with data that was made for it and without a network:

| With two million entries in one repository | |
|---|---|
| The last 50 entries of an issue and its branch | 1 to 7 ms |
| Writing one entry | 0.6 ms |
| Copying the last 200,000 | 0.35 s |
| The last 50 of an issue if its branch has a million pushes of its own | 0.2 to 0.4 s |
