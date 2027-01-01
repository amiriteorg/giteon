-- What people and agents have done with Giteon in a repository. Entries are only added, and each holds the hash of the one before,
-- so that whoever has kept one can tell if an older one was changed. See internal/record.
CREATE TABLE records (
  repository_id bigint NOT NULL, -- Forgejo's
  number        bigint NOT NULL, -- 1, 2, 3 and so on in the repository
  began         bigint NOT NULL, -- that of the entry that says how this began, or its own
  issue         bigint,          -- the task it belongs to, if any
  branches      text[] NOT NULL, -- those that it is about. For a push, this is the only way to a task
  entry         text NOT NULL,   -- JSON. Its hash is that of exactly these bytes
  hash          bytea NOT NULL,
  PRIMARY KEY (repository_id, number)
);
CREATE INDEX ON records (repository_id, issue, number);
-- An entry has few branches, and with fastupdate each look would go through all that came last.
CREATE INDEX ON records USING gin (branches) WITH (fastupdate = off) WHERE issue IS NULL;
CREATE INDEX ON records USING gin (branches) WITH (fastupdate = off) WHERE issue IS NOT NULL;

-- This is against mistakes. Whoever administrates the database can get around it, and then the hashes show it.
CREATE FUNCTION records_stay() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'records are only added';
END $$;
CREATE TRIGGER records_stay BEFORE UPDATE OR DELETE OR TRUNCATE ON records EXECUTE FUNCTION records_stay();

-- The entries about proposals that began, as long as nobody knows how they ended.
ALTER TABLE task_agents ADD COLUMN began bigint[] NOT NULL DEFAULT '{}';
