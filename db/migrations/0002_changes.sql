-- Repositories that Giteon follows, how it last saw them, and what changed since. Forgejo is the authority: all of
-- this can be deleted and read again, except for the list of changes.

CREATE TABLE followed (
  repository_id bigint PRIMARY KEY, -- Forgejo's
  secret        bytea NOT NULL,     -- encrypted; Forgejo signs its messages about this repository with it
  due_at        timestamptz NOT NULL DEFAULT now(), -- when to look again
  hints         bigint NOT NULL DEFAULT 0, -- counts the messages, so that one during a look isn't lost
  leased_until  timestamptz, -- somebody is looking
  failures      integer NOT NULL DEFAULT 0, -- in a row
  problem       text, -- why the last look failed
  -- Reading the pull requests can fail while the rest works.
  pulls_read_at  timestamptz, -- the last time that all of them were read, and not only those with a new time
  pulls_wait     timestamptz, -- reading all of them has failed, so not again before this
  pulls_failures integer NOT NULL DEFAULT 0, -- in a row
  pulls_skipped  integer NOT NULL DEFAULT 0, -- how many of them couldn't be read, because the forge says too much
  pulls_unknown  integer NOT NULL DEFAULT 0, -- and how many of those Giteon has never seen
  pulls_missing  boolean NOT NULL DEFAULT false, -- pull requests may have changed without Giteon knowing it
  followed_at   timestamptz NOT NULL DEFAULT now(),
  checked_at    timestamptz -- the last look that worked
);
CREATE INDEX ON followed (due_at);

CREATE TABLE refs (
  repository_id bigint NOT NULL REFERENCES followed ON DELETE CASCADE,
  name          text NOT NULL,
  object_id     text NOT NULL,
  PRIMARY KEY (repository_id, name)
);

CREATE TABLE pull_requests (
  repository_id bigint NOT NULL REFERENCES followed ON DELETE CASCADE,
  number        bigint NOT NULL,
  state         text NOT NULL CHECK (state IN ('open', 'closed', 'merged')),
  updated_at    timestamptz NOT NULL,
  PRIMARY KEY (repository_id, number)
);

-- Written together with the two tables above, one look at a time, so ids grow in the order in which they appear.
CREATE TABLE changes (
  id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  repository_id bigint NOT NULL REFERENCES followed ON DELETE CASCADE,
  kind          text NOT NULL CHECK (kind IN ('ref', 'pull_request')),
  name          text NOT NULL,
  before        text, -- NULL: it is new
  after         text, -- NULL: it is gone
  seen_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON changes (repository_id, id);
CREATE INDEX ON changes (seen_at);
