# ADR 0008: Agents, and what they may do

**2026-12-31. Proposed.** Work package GIT-040.

## Decision

An agent is a program that works in repositories for a person. In Giteon it is a member of its own, with a name and an
owner, and not a person's account that a program uses. **It never gets anything that Forgejo accepts.** It has a key,
and the key is good for one thing: asking for a *lease*. A lease opens one repository for an hour, and only at Giteon's
own Git address. Giteon checks it at every request, reads what a push wants to change, and passes on the rest.

- **Two people decide.** The owner makes the agent, and an administrator of the repository lets it in, for 90 days at
  most. Both can end that at any time, and it ends at the agent's next request.
- **An agent may never do more than its owner.** At every request, Giteon asks Forgejo as the owner whether they may
  write to the repository. If they lose that right, or their account is locked, the agent has lost it too.
- **An agent reads the repository, and writes only to branches that begin with `agents/<its name>/`.** Everything else
  is refused before it reaches Forgejo: other branches, tags, notes, `refs/for/` (which would open a pull request) and
  push options. If one ref of a push is refused, nothing is pushed.
- **Giteon passes a push on with a second account of its own**, `giteon-agents`. It isn't an administrator of anything,
  sees only repositories that were shared with it, and is not on the list of those who may merge. So a protected branch
  has two locks: Giteon's and Forgejo's.
- **The database holds only keyed hashes** of keys and leases. Whoever can read or change it can't make one.
- **A name is never given to another agent**, because it is in the names of the branches.

Forgejo can limit a token to a repository, but not to some branches or to an hour. So a token of its own could not
express what an agent may do, and every one that was handed out would have to be found again to end it.

The docket asked for OAuth tokens or JWTs. These are random strings instead, looked up at each request. A JWT can be
checked without a database, but Giteon has to ask one anyway to know whether the lease was ended. Without JWTs there is
no key for signing them that could be lost, and nothing in them that could be believed by mistake.

## The owner's sign-in

Only Forgejo's answer to the person themselves shows everything. Lists that others can read still name somebody whose
account was locked. So Giteon has to ask as the owner, also when they aren't there.

**It therefore keeps a person's sign-in after they sign out, for as long as one of their agents may work somewhere.**
The page says so. It goes with the last agent. If the owner withdraws Giteon's consent in the forge, their agents stop
at once.

## Limits

- An agent can read the whole repository with all its branches, not only the part that it needs.
- Large files (LFS) don't work through Giteon yet.
- A transfer that has begun is not cut when the lease ends. It may take an hour, and stand still for a minute.
- A push may have 1 GiB.
- In Forgejo, `giteon-agents` has pushed the branch. Giteon's log knows which agent it was. That belongs on the page
  too, with GIT-043.
- An agent can put workflow files into its branches. Nothing runs them today. When builds come, they have to treat these
  branches like those of a stranger.
- An agent can't open a pull request yet. A person does that from the agent's branch. That is GIT-041.
- When the last agent's time in a repository runs out, `giteon-agents` stays there until an administrator removes it
  or lets another agent in and out again. Without an agent, nobody can use it.
- Forgejo's sign-in for Giteon ends if nobody uses it for about 30 days. Then the owner has to sign in again.
- Whoever takes over a running giteond can write to all repositories with agents, and as every person whose sign-in it
  keeps ([ADR 0006](0006-sign-in.md)).
- Restoring a backup also brings back what was ended since then: an agent that was removed, and its old key. Their time
  in a repository still ends when it would have.
- After `lab.sh sign-out-everybody`, every agent needs a new key, and an administrator has to let each one in again.

The tests are in `cmd/giteond/agents_test.go`, `internal/gateway` (which compares its reading of a push with Git's own)
and `tests/lab/agents_test.go` (with the real forge). [docs/agents.md](../agents.md) says how to use agents.
