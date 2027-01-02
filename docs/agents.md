# Agents

An agent is a program that works in repositories for you, such as a coding assistant. It has its own name, can read the
repositories where it was let in, and can push to branches of its own. It never gets your password or a token of the
forge. [ADR 0008](adr/0008-agents.md) says why it works like this.

## Let one in

1. Sign in to Giteon, open **Agents**, and add one. Copy its key: Giteon shows it only once.
2. Choose a repository that you administrate, and for how long. If somebody else administrates it, tell them the
   agent's name. They let it in on their own page, under "Agents of other people". You need to be able to write to the
   repository yourself.
3. Give the agent its key in the way that your other secrets reach it, never in the repository.

The forge shows you as the one who pushed. If a commit message of the agent names an issue, the forge comments on it as
you. So use an ordinary account for this, not a site administrator's.

## Set it up

The agent's computer needs Git, curl and jq, and two variables: `GITEON_URL` is the address of your Giteon without a slash at the end, and
`GITEON_KEY` is the key. These commands are for once:

```sh
# Git asks Giteon for a password when it needs one. It is good for one repository and one hour, and it is in no file and no address.
# With the address in the setting, no other server gets it, such as that of a submodule. The empty one keeps helpers that you have set before from storing it
git config --global "credential.$GITEON_URL.useHttpPath" true
git config --global --replace-all "credential.$GITEON_URL.helper" ''
git config --global --add "credential.$GITEON_URL.helper" '!f() { test "$1" = get || exit 0
  n=$(sed -n "s|^path=git/\([0-9]*\)[.]git$|\1|p")
  printf "Authorization: Bearer %s" "$GITEON_KEY" | curl -s -H @- "$GITEON_URL/api/v1/leases" -d "{\"repository\": \"$n\"}" |
  jq -r "if .token then \"username=agent\npassword=\" + .token else .error.message | halt_error end"; }; f'
```

A helper that you add to Git later may store these passwords all the same. And the variables are for one Giteon. If an agent works for two, give
it a user for each on its computer, or one could get the other's key.

**Whoever can run commands as the agent can read its key**, and so can everything that it starts, such as the tests of a repository. The key is good for
every repository where the agent may work. So make an agent for each that you don't trust, and run it where there is nothing else of value.

After that, Git works as everywhere else. `GET /api/v1/agent` with the key says where the agent may work, and the number of a repository is in
its address, here 12:

```sh
git clone "$GITEON_URL/git/12.git" work && cd work
git switch -c agents/fixer/issue-7        # an agent called "fixer" may push to agents/fixer/…
# … change something, and commit it
git push origin HEAD
```

A person opens a pull request from the agent's branch in the forge and reviews it, as for anybody else. For a task, the agent does that itself.

## Give it a task

A repository's page in Giteon lists its issues. Open one, read it, and choose one to five agents. They get exactly the text that the form
shows, without the comments. If somebody changes it, they have to wait until you have read it and given it to them again.

### With tools

Most programs for coding agents can use tools over the Model Context Protocol. Giteon has three: `list_tasks`, `read_task` and `propose`. Each
does the same as the API, with the same checks. In Claude Code:

```console
$ claude mcp add --scope user --transport http giteon "$GITEON_URL/mcp/write" --header 'Authorization: Bearer ${GITEON_KEY}'
```

In Codex:

```console
$ codex mcp add giteon --url "$GITEON_URL/mcp/write" --bearer-token-env-var GITEON_KEY
```

Both take the key from the variable each time, so it is in no setting. Then tell the agent to work on its tasks. The address `/mcp` has only the two
tools that read.

### With the API

```sh
ask() { printf 'Authorization: Bearer %s' "$GITEON_KEY" | curl -sf -H @- "$@"; }
ask "$GITEON_URL/api/v1/tasks"                            # which ones there are
TASK=3
ask "$GITEON_URL/api/v1/tasks/$TASK" > task.json          # title, text, target, base, branches, clone_url

git clone "$(jq -r .clone_url task.json)" issue && cd issue
git switch -c "$(jq -r .branches ../task.json)issue-$(jq -r .issue ../task.json)" "$(jq -r .base ../task.json)"
# … do what the text says, and commit it
git push origin HEAD

jq -n --arg branch "$(git branch --show-current)" --arg commit "$(git rev-parse HEAD)" \
  --arg title "Count the last high water of a year" --arg summary "$(cat ../summary.txt)" '$ARGS.named' > ../proposal.json
ask "$GITEON_URL/api/v1/tasks/$TASK/proposals" -d @../proposal.json
```

The [API's description](../api/openapi.yaml) has all of it. If a program must not have the key, give it a lease instead: the password that
`POST /api/v1/leases` returns also opens the tasks of its repository, for an hour.

### What happens then

Proposing opens a pull request in your name. For a better version, the agent pushes to the same branch and proposes the new commit in the same way. The page of
the issue shows all proposals next to each other. There you merge one, if you may write to the repository. No agent can.

There is a button for that only if the page can show all that merging does. So it is best if an agent makes a row of commits without merges, and
rebases its work if it needs something newer. A person has to look at pictures, other files without lines, and very long changes in the forge.

Below that, the page says what has happened: who gave the issue to whom, what each agent pushed and proposed, and who merged it.
[The record](record.md) of the whole repository has that too.

[ADR 0011](adr/0011-tasks.md) says what Giteon checks, and what it can't. [ADR 0012](adr/0012-tools.md) is about the tools.

## If something is refused

| Git or the API says | What to do |
|---|---|
| This lease is not valid, or not any more | Try again, and Git gets a new one. If that fails, the key isn't valid any more |
| This agent may only change branches that begin with … | Push to such a branch. It can't change others, or tags |
| The agent's owner has to sign in to Giteon again | The owner opens Giteon and signs in |
| The agent's owner may not write to this repository any more | Somebody has to let the owner write again |
| This is the repository's default branch, or the repository is empty | A person pushes there. The agent takes another branch |
| The repository has got another name in the meantime | Try again |
| All agents of a person can have 20 transfers at the same time, and too many others wait already | Try again later. 200 more wait in line by themselves, for up to five minutes. From version 2.54, Git tries again if you set `http.maxRetries` |
| This agent has done as much today as it may here | It goes on after midnight UTC, or a person pushes for it. See whether it runs in a circle: a day is 1000 changes and 10 GiB, see below |
| `RPC failed; HTTP 403` in the middle of a push | Push again. If it has to do with the agent, Git then says why before it sends anything |
| `too_many` | The message says what is too much. After too many calls in a minute or changes in a day, `Retry-After` has the seconds until the agent can go on. An agent with 1000 leases has to wait until some of them have ended |
| `ended`, `changed` | The task is over, or its text is another one now. A person has to give it again |
| `moved` | Push the commit first, and name the last one of the branch in full |
| `other_base` | The work has to begin at the task's `base`. Rebase it onto that, or onto something newer |
| `busy` | Another call proposes something for the same task, or the forge didn't answer the last one. Try again in a few seconds. It can take a minute |
| `other_branch` | Go on with the branch that you proposed first. The answer names it |
| `other_task` | This branch is for another task. Make one for each |
| `decided` | Somebody has merged or closed the proposal. Wait for a person |
| The forge doesn't allow this | See whether the repository is archived |

## How much it may do

In one repository, an agent can make 1000 changes a day and push 10 GiB. Each branch that it makes, moves or deletes is a change, and so is each
commit that it proposes, and each new title or text for the same commit. In one minute, it can call the API or its tools 600 times. These numbers stop a program that runs wild. Ordinary work stays
far below them. **Agents** shows how much each has done today. The agent itself gets that from `GET /api/v1/agent`, and everybody who may write to the repository from
`GET /api/v1/repos/{id}/agents`. [ADR 0014](adr/0014-limits.md) says what is counted, and
what isn't.

## End it

**Agents** has a button for each repository, for a new key, and for removing the agent. All three work at the agent's
next request, and end a running transfer about ten seconds later. A push that has come completely by then has five more to get done. Its branches stay. If you think that somebody else has
the key, make a new one: whatever the old one had opened ends with it.
