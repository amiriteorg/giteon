-- A task is an issue in the forge that somebody has given to agents. Its text stays in the forge, which also decides who
-- may see it. Here is only what the forge can't know.

CREATE TABLE tasks (
  id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  repository_id bigint NOT NULL, -- Forgejo's
  issue         bigint NOT NULL, -- its number in the repository
  text_hash     bytea NOT NULL,  -- a keyed hash of what the person has read, see internal/tasks
  target        text NOT NULL,   -- the branch that the work is for
  base          text NOT NULL,   -- the last commit there, at which all of the work begins
  given_by      bigint NOT NULL, -- Forgejo's number of the person
  given_at      timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL,
  UNIQUE (repository_id, issue),
  UNIQUE (id, repository_id)
);

-- Who works on it, and what each has proposed.
CREATE TABLE task_agents (
  task_id       bigint NOT NULL,
  repository_id bigint NOT NULL, -- that of the task
  agent_id      bigint NOT NULL REFERENCES agents,
  read_at       timestamptz, -- when it first got the text
  branch        text,        -- since it first began to propose something
  commit        text,        -- what it proposes
  pull          bigint,      -- the number of the pull request
  proposed_at   timestamptz,
  offered       text,        -- for which commit a call has asked the forge for a pull request, until Giteon knows how that ended
  newest        bigint,      -- the number of the last pull request before that. One from the call has a higher one
  busy_until    timestamptz, -- while a call proposes something, no other can
  off           boolean NOT NULL DEFAULT false, -- somebody has taken it off the task, but there may be a pull request
  PRIMARY KEY (task_id, agent_id),
  FOREIGN KEY (task_id, repository_id) REFERENCES tasks (id, repository_id) ON DELETE CASCADE,
  UNIQUE (repository_id, branch), -- for the same target, the forge has one open pull request for a branch, so there can't be two tasks on it
  CHECK (num_nulls(commit, pull, proposed_at) IN (0, 3) AND (branch IS NOT NULL AND offered IS NULL AND NOT off OR commit IS NULL)),
  CHECK (branch IS NOT NULL AND newest IS NOT NULL AND busy_until IS NOT NULL OR offered IS NULL AND newest IS NULL)
);
CREATE INDEX ON task_agents (agent_id);
