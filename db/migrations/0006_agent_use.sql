-- What an agent has done in a repository on a day, in UTC. It stays if the access ends, so that a new access is no new day.
CREATE TABLE agent_use (
  agent_id      bigint NOT NULL,
  repository_id bigint NOT NULL, -- Forgejo's
  day           date NOT NULL,
  changes       integer NOT NULL, -- of branches, and of what it has proposed
  bytes         bigint NOT NULL,  -- that it has pushed, also if nobody took them
  PRIMARY KEY (agent_id, repository_id, day)
);
