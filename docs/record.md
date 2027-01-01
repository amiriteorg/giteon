# What happened in a repository

Giteon writes down what people and agents do with it in a repository: who lets which agent in, who gives an issue to whom, what an agent
pushes and proposes, and who merges that or anything else. The page of an issue shows what belongs to it. Whoever may write to the repository can get a copy of
all of it there, with **Keep a copy** under "What happened". The API has it at `GET /api/v1/repos/{id}/record`, and with `?after=` and a number
only what came after that entry.

Each line is one entry with its hash. Each entry also has the hash of the one before. So if somebody changes, removes or inserts one later, all
hashes after it are different. **Keep the last number and hash somewhere else**, such as in a message to yourself. Without them, whoever administrates Giteon's database could write all of
it anew, and nobody would notice.

This checks a copy. It doesn't need Giteon:

```python
import hashlib, json, sys
number, last = 0, ""
kept = (int(sys.argv[1]), sys.argv[2]) if sys.argv[1:] else None
for line in sys.stdin.buffer.read().splitlines():
    said, body = line[9:73].decode(), line[83:-1]
    entry = json.loads(body)
    if kept and number == 0 and entry["number"] in (kept[0], kept[0] + 1):  # a copy can begin there, and not only with the first entry
        number, last = (kept[0] - 1, entry["previous"]) if entry["number"] == kept[0] else kept
    assert hashlib.sha256(body).hexdigest() == said, f"entry {entry['number']} was changed"
    assert (entry["previous"], entry["number"]) == (last, number + 1), f"entry {entry['number']} doesn't follow entry {number}"
    number, last = entry["number"], said
    assert not kept or number != kept[0] or last == kept[1], f"entry {number} isn't the one that you kept"
assert not kept or number >= kept[0], "the entry that you kept isn't there"
print(number, last)
```

The first time, `python3 check.py < record.jsonl` only says whether the copy fits together. It prints the last number and hash, and those are for you to keep. Every
time after that, give them to it, as in `python3 check.py 4711 9f86d0… < record.jsonl`. Then it also says whether everything up to entry 4711 is still what it was. For
that, a copy from `?after=4710` is enough, because entry 4711 is the first in it.

## What an entry says

| `what` | Who | What has happened |
|---|---|---|
| `allowed` | a person | They let an agent work in the repository, `until` a time. After that, the access is over without another entry |
| `disallowed` | a person | They have ended that earlier, or removed the agent |
| `new_key` | a person | The agent has another key. Everything that it had begun with the old one has ended |
| `given`, `ended` | a person | They give an issue to these agents, or end that for all of them |
| `read` | an agent | It gets the text of the issue for the first time |
| `pushing`, `pushed` | an agent | It asks to change these branches. Then the forge has said for each whether it took it |
| `proposing`, `proposed`, `unproposed` | an agent | It asks to propose this commit. Then this pull request is its proposal, or that has failed |
| `describing`, `described`, `undescribed` | an agent | It asks to change the title or the text of its pull request. Then the forge has done it, or refused |
| `merging`, `merged`, `unmerged` | a person | They ask to merge this commit. Then the forge has done it, or refused. If it isn't what an agent has proposed, there is no `agent`, `issue` or `branch` |

`person`, `issue` and `pull_request` are the forge's numbers. There are no names of people, no titles and no texts, because the forge decides who
may see those. But the agent chooses the names of its branches, and those stay here. The name of an agent is never used again, not even after somebody has removed it.

What happens in the forge has two entries: one before Giteon asks, and one after the forge has answered. The second has the number of the first in
`ends`, and sometimes those of several that nobody knew more about. If no entry names the first one, Giteon hasn't heard how it ended, and the forge knows more. That is so if
the forge doesn't answer, or if it needs more than five seconds for a push after the access of the agent has ended. It also is so while a push goes on. Giteon
doesn't ask at all if it can't write the first one.

Some things aren't here:

- what people do in the forge itself. A merge that somebody makes there has no entry;
- when an agent gets a lease, and what it fetches. Until its access ends, it can read all of the repository;
- pushes that Giteon has refused. They are only in its log.

On the page of an issue, a push belongs to the issue for which its branch is proposed next, or was last.
