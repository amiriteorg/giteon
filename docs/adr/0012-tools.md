# ADR 0012: Tools for agents

**2027-01-01. Accepted for the lab.** Work package GIT-042.

## Decision

Programs for coding agents, such as Claude Code and Codex, can use tools over the Model Context Protocol (MCP). Giteon has three for
them: `list_tasks`, `read_task` and `propose`. So an agent needs no instructions about the API to find its tasks and to say when it is done.

- **A tool is a request to the API in another form.** Both call the same code and give the same answers. A tool grants nothing: at each
  call, Giteon checks the agent's key, whether the agent may work in the repository, whether its owner may still write there, and whether the
  task is for it.
- **Who wants a tool that writes has to ask for it.** `/mcp` only has the two that read. `/mcp/write` also has `propose`. That is no lock, as the
  same key opens both, but a program that should only look gets no tool for more. There is none that gives a task or merges: a person does
  that, and a program that does it in their name would be what [ADR 0008](0008-agents.md) avoids.
- **No tool gives out a secret.** The program that runs the model sends the key, and Git gets its passwords from a helper. What a tool
  answers goes to the model, and from there into logs. But a model that can run commands can read the key, see the limits.
- **The key now opens the agent's tasks too**, not only a lease. That grants nothing new, because whoever has the key could get a lease for each of these
  repositories. Git still refuses the key. Before, an agent had to get a new lease every hour, or its proposal failed after longer work.
- **An agent can have 1000 leases at the same time** instead of 100, because Git's helper now gets one for each clone, fetch and push.

## The protocol

Giteon follows the version of 2026-07-28. It has no sessions: each request names the version and what the program can do, and stands by
itself. So nothing is kept, and it doesn't matter which process answers. Giteon always answers with one JSON object and never with a stream,
as no tool sends news while it works. Programs from before that version begin with a handshake. Giteon answers it for the versions of
2025-11-25 and 2025-06-18, and then serves them in the same way.

These are less than 300 lines of our own. Version 1.9.1 of the official library for Go has about 21,000 and needs more modules, most of that for what
Giteon doesn't have, such as streams, sessions, prompts and OAuth.

The protocol's official test (`@modelcontextprotocol/conformance` 0.2.0) ran against Giteon with the real forge on 2027-01-01, with eight of its scenarios:
`server-stateless`, `tools-list`, `caching` and `dns-rebinding-protection` for the newest version, `server-initialize`, `ping` and `tools-list` for 2025-11-25, and `tools-list` for
2025-06-18. 40 of 47 checks passed. The other seven are about what Giteon doesn't have. Four need special tools for the test, which answer with a stream or ask the
program for something, and three need prompts and resources. That test doesn't call Giteon's own tools, so our tests do. Claude Code 2.1.358 connected with the command in
[the guide](../agents.md), also from another folder, listed the tools, and kept no key in its settings. Codex was not tried, and no model has done a task with the tools yet.

## Limits

- **Whoever can run commands as the agent has its key**, as Git needs it: the model itself, and each program that it starts, such as the tests of a repository.
  The key opens all repositories where the agent may work, until its owner makes a new one or somebody ends the access. Only a sandbox that keeps the key
  outside could change that.
- Giteon doesn't limit how often an agent calls a tool. The protocol asks for that. Each call costs the forge one or a few requests, as in the API,
  and a list costs one for each repository with a task.
- If the forge fails for one repository, an agent gets an error instead of its list, as the forge could be away for the others too. It can still
  read a task whose number it knows.
- Giteon asks the forge about 100 repositories for a list, those with the newest tasks. If the agent has tasks in more, or if the forge says too much
  about one, the list says in how many repositories tasks may be missing, but not in which. It doesn't say that it ends after 100 tasks.
- If the forge has locked the account of the agent's owner, or their consent covers too little, the list is empty. Reading a task, proposing and asking
  for a lease say that the owner may not write.
- Nothing says whether an agent used a tool or the API. What it has read and proposed is in the record ([ADR 0013](0013-record.md)), and its lists
  aren't.
- The protocol describes a sign-in with OAuth, where a person agrees in the browser and never copies a key. Giteon doesn't have that, so
  programs that only know that way can't connect. The protocol allows other ways to sign in.
- Whoever runs the agent decides whether it may use a tool without being asked. Giteon says of each tool whether it only reads, but the
  program doesn't have to care.
- The text of a task comes from an issue, and anybody can write one. A person has read it before the agent gets it
  ([ADR 0011](0011-tasks.md)). That is the protection; nothing in the tools recognizes a text that wants to mislead an agent.
- If a program hangs up while `propose` is at work, it goes on, as with the API. Calling it again gives the same answer.
- An agent doesn't learn from a tool why a person has closed its proposal, or what they want changed.
- Each of Git's passwords is a request to Giteon and to the forge more.

The tests are in `cmd/giteond/tools_test.go` and `tests/lab/tools_test.go` (with the real forge).
