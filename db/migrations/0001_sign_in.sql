-- Who is signed in. Names, email addresses and permissions stay in Forgejo, which is asked every time.

-- One row per person, however many browsers they use: Forgejo counts the refresh tokens of a person and an
-- application together, so a second set of tokens would break the first.
CREATE TABLE grants (
  forge_user_id     bigint PRIMARY KEY,
  consent_id        bigint NOT NULL, -- Forgejo's; a new one means that the person withdrew the one before
  counter           bigint NOT NULL, -- Forgejo's; the higher one is newer
  tokens            bytea NOT NULL,  -- encrypted, see internal/auth
  access_expires_at timestamptz NOT NULL,
  expires_at        timestamptz NOT NULL -- when the last session ends
);
CREATE INDEX ON grants (expires_at);

-- One row per browser. It ends with the grant.
CREATE TABLE sessions (
  id            bytea PRIMARY KEY, -- a keyed hash of the cookie, see internal/auth
  forge_user_id bigint NOT NULL REFERENCES grants ON DELETE CASCADE,
  expires_at    timestamptz NOT NULL
);
CREATE INDEX ON sessions (forge_user_id);
CREATE INDEX ON sessions (expires_at);
