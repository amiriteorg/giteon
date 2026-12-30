#!/bin/bash
# Runs once, when the data directory is empty. One login role per application, each owning only its
# own database. Nobody may connect to a database they do not own.
set -euo pipefail

for app in forgejo giteon; do
  # psql reads the password from the secret file itself, so it never appears in a process list.
  psql -v ON_ERROR_STOP=1 -v app="$app" -v file="/run/secrets/${app}_db_password" --username postgres <<'SQL'
\set password `cat :file`
CREATE ROLE :"app" LOGIN PASSWORD :'password'
  NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 100;
CREATE DATABASE :"app" OWNER :"app" TEMPLATE template0 ENCODING 'UTF8';
REVOKE ALL ON DATABASE :"app" FROM PUBLIC;
SQL
done

psql -v ON_ERROR_STOP=1 --username postgres <<'SQL'
REVOKE CONNECT ON DATABASE postgres FROM PUBLIC;
REVOKE CONNECT ON DATABASE template1 FROM PUBLIC;
SQL
