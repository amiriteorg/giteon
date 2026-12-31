-- Agents are programs that work in repositories for a person. Forgejo doesn't know them. They reach repositories only
-- through Giteon, which asks Forgejo each time whether that person may still write there.

CREATE TABLE agents (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name       text NOT NULL UNIQUE, -- nobody gets it again, because its branches are called after it
  owner_id   bigint NOT NULL,      -- Forgejo's number of the person
  key_hash   bytea UNIQUE,         -- a keyed hash, see internal/agents; NULL: the agent was removed
  created_at timestamptz NOT NULL DEFAULT now(),
  used_at    timestamptz           -- the last lease
);
CREATE INDEX ON agents (owner_id);

-- Where an agent may work. An administrator of the repository decides that.
CREATE TABLE agent_access (
  agent_id      bigint NOT NULL REFERENCES agents,
  repository_id bigint NOT NULL, -- Forgejo's
  allowed_by    bigint NOT NULL, -- Forgejo's number of the administrator
  allowed_at    timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL,
  PRIMARY KEY (agent_id, repository_id)
);
CREATE INDEX ON agent_access (repository_id);
CREATE INDEX ON agent_access (expires_at);

-- People whose agents may work somewhere. Giteon asks Forgejo as them, so it keeps their sign-in, also without a session.
CREATE VIEW agent_owners AS
  SELECT DISTINCT a.owner_id FROM agents a JOIN agent_access x ON x.agent_id = a.id WHERE x.expires_at > now();

-- What an agent shows to Git, for a short time and one repository. It ends with the access.
CREATE TABLE leases (
  id            bytea PRIMARY KEY, -- a keyed hash of the token
  agent_id      bigint NOT NULL,
  repository_id bigint NOT NULL,
  expires_at    timestamptz NOT NULL,
  FOREIGN KEY (agent_id, repository_id) REFERENCES agent_access ON DELETE CASCADE
);
CREATE INDEX ON leases (agent_id, repository_id);
CREATE INDEX ON leases (expires_at);
