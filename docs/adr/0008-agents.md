# ADR 0008: Agents, and what they may do

**2026-12-31. Accepted for the lab.** Work package GIT-040.

## Decision

An agent is a program that works in repositories for a person. In Giteon it is a member of its own, with a name and an
owner, and not a person's account that a program uses. **It never gets anything that Forgejo accepts.** It has a key,
and the key is good for two things: for its tasks ([ADR 0012](0012-tools.md)), and for asking for a *lease*. A lease opens one repository for an hour, and only at Giteon's
own Git address. Giteon checks it at every request, reads what a push wants to change, and passes on the rest.

- **Two people decide.** The owner makes the agent, and an administrator of the repository lets it in, for 90 days at
  most. Both can end that at any time. It then ends at the agent's next request, and a running transfer about ten seconds
  later.
- **An agent may never do more than its owner.** At every request, Giteon asks Forgejo as the owner whether they may
  write to the repository. If they lose that right, or their account is locked, the agent has lost it too.
- **An agent reads the repository, and writes only to branches that begin with `agents/<its name>/`.** Everything else
  is refused before it reaches Forgejo: other branches, tags, notes, `refs/for/` (which would open a pull request) and
  push options. So are the default branch, whatever its name is, and the first branch of an empty repository, which would
  become the default one. If one ref of a push is refused, nothing is pushed. Giteon also takes push options out of what the forge offers, because some clients
  ask for everything that a server offers.
- **Giteon passes everything on as the agent's owner**, with the sign-in that they gave it. See below.
- **The database holds only keyed hashes** of keys and leases. Whoever can read or change it can't make one.
- **A name is never given to another agent**, because it is in the names of the branches.

Forgejo can limit a token to a repository, but not to some branches or to an hour. So a token of its own could not
express what an agent may do, and every one that was handed out would have to be found again to end it.

The docket asked for OAuth tokens or JWTs. These are random strings instead, looked up at each request. A JWT can be
checked without a database, but Giteon has to ask one anyway to know whether the lease was ended. Without JWTs there is
no key for signing them that could be lost, and nothing in them that could be believed by mistake.

## Why the forge sees the owner

Forgejo reads the messages of the commits in a push. If one names an issue, such as `alice/secret#1`, Forgejo comments
on it with the rights of whoever pushed, in any repository. No setting turns the comments off.

At first, one account of Giteon's own pushed for all agents, so it could write to every repository with agents. An
independent review showed with the real forge what follows: an agent of somebody who can't even see `alice/secret`
closed an issue there. With an account for each repository that couldn't happen, but only a site administrator can make
accounts, and giteond must not be one.

As the owner, a push can cause only what they could do themselves. That has three costs:

- **The forge names the owner as the one who pushed.** In Giteon, the agent is a member of its own; in the forge, only
  the branch's name shows it.
- **An agent's commit message can comment on issues wherever its owner may.** It can also close them if the repository's
  setting "Close an issue via a commit made in a non default branch" is on, or if the issue was tied to the agent's
  branch.
- **Where the owner may push themselves, Giteon's check is the only lock.** Protect the default branch, so that Forgejo
  refuses a push to it from the owner too.

The owner may administrate the repository, and administrators can get around branch protection. An agent can't: that
takes the forge's pages or its API, and Giteon passes on neither. Still, agents should belong to an ordinary account and
not to a site administrator's, which may write everywhere.

## The owner's sign-in

Only Forgejo's answer to the person themselves shows everything. Lists that others can read still name somebody whose
account was locked. So Giteon has to ask as the owner, also when they aren't there.

**It therefore keeps a person's sign-in after they sign out, for as long as one of their agents may work somewhere.**
The page says so. It goes with the last agent. If the owner withdraws Giteon's consent in the forge, their agents stop
at once.

## Limits

- An agent can read the whole repository with all its branches, not only the part that it needs.
- Large files (LFS) don't work through Giteon yet.
- A transfer ends with the lease, so a large one should begin with a new lease. It may stand still for a minute. If the
  forge or the database doesn't answer in between, it goes on until then.
- A push may have 1 GiB, and change about 500 branches. All agents of a person can have 20 transfers at the same time,
  and 200 more wait in line ([ADR 0010](0010-speed.md)). [ADR 0014](0014-limits.md) has the limits for a day.
- The forge names an agent's owner as the one who has pushed. Which agent it was is in Giteon's record ([ADR 0013](0013-record.md)).
- An administrator of a repository can find out the names of agents whose owners may write there, by trying out numbers.
- A person can use up 200 names, with those of removed agents.
- An agent can put workflow files into its branches. Nothing runs them today. When builds come, they have to treat these
  branches like those of a stranger.
- An agent opens a pull request only for a task that a person has given it ([ADR 0011](0011-tasks.md)). For everything else, a person
  does that from the agent's branch.
- Forgejo's sign-in for Giteon ends if nobody uses it for about 30 days. Then the owner has to sign in again.
- Whoever takes over a running giteond can act as every person whose sign-in it keeps ([ADR 0006](0006-sign-in.md)).
- Restoring a backup also brings back what was ended since then: an agent that was removed, and its old key. Their time
  in a repository still ends when it would have.
- After `lab.sh sign-out-everybody`, every agent needs a new key, which only its owner can make. It may then work where
  it could before.

The tests are in `cmd/giteond` (`agents_test.go`, `transfers_test.go`), `internal/gateway` (which compares its reading of a push with Git's own)
and `tests/lab/agents_test.go` (with the real forge). [docs/agents.md](../agents.md) says how to use agents.
