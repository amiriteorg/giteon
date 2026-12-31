# Agents

An agent is a program that works in repositories for you, such as a coding assistant. It has its own name, can read the
repositories where it was let in, and can push to branches of its own. It never gets your password or a token of the
forge. [ADR 0008](adr/0008-agents.md) says why it works like this.

## Let one in

1. Sign in to Giteon, open **Agents**, and add one. Copy its key: Giteon shows it only once.
2. Choose a repository that you administrate, and for how long. If somebody else administrates it, tell them the
   agent's name. They let it in on their own page, under "Agents of other people". You need to be able to write to the
   repository yourself.
3. Give the agent its key in a way that your other secrets reach it, never in the repository.

## What the agent does

It needs Git and something that can send an HTTP request. `GITEON_URL` is the address of your Giteon, and 12 is the
number of the repository, which the page shows.

```sh
# A lease for one repository, for an hour
LEASE=$(curl -sf "$GITEON_URL/api/v1/leases" -H "Authorization: Bearer $GITEON_KEY" \
  -d '{"repository": "12"}' | jq -r .token)
export LEASE

# Git asks for the lease when it needs it, so it is in no file and no address
git config --global credential.helper '!f() { echo username=agent; echo "password=$LEASE"; }; f'

git clone "$GITEON_URL/git/12.git" work && cd work
git switch -c agents/fixer/issue-7        # an agent called "fixer" may push to agents/fixer/…
# … change something, and commit it
git push origin HEAD
```

The answer to `POST /api/v1/leases` also has the address to clone, the default branch, and what the names of the agent's
branches have to begin with. `GET /api/v1/agent` with the key says where the agent may work. The
[API's description](../api/openapi.yaml) has all of it.

After that, a person opens a pull request from the agent's branch in the forge and reviews it, as for anybody else.

## If something is refused

| Git or the API says | What to do |
|---|---|
| This lease is not valid, or not any more | Get a new one with the key. If that fails, the key isn't valid any more |
| This agent may only change branches that begin with … | Push to such a branch. It can't change others, or tags |
| The agent's owner has to sign in to Giteon again | The owner opens Giteon and signs in |
| The agent's owner may not write to this repository any more | Somebody has to let the owner write again |
| Agents have no access to this repository any more | An administrator lets the agent in again |

## End it

**Agents** has a button for each repository, for a new key, and for removing the agent. All three work at the agent's
next request. Its branches stay. If you think that somebody else has the key, make a new one: whatever the old one had
opened ends with it.
