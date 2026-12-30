# Backup and restore

[ADR 0003](../adr/0003-backup-format.md) explains the design and its limits.

## Take a backup

```sh
infra/scripts/backup.sh keys     # once, lab only
infra/scripts/backup.sh          # prints the new folder
```

Forgejo and `giteond` stop for a moment. If a step fails, the script starts them again and leaves the
folder with the ending `.partial`. A `.partial` folder is not a backup. If the script itself is killed, run
`lab.sh up` and remove the lock folder that the next run names.

Outside a lab, make the age key on another machine and keep it there. Put only `recipients.txt`,
`signing_key` and `allowed_signers` on the server. The [server playbook](server.md) does that, and runs a
backup every day.

## Copy it off the host

`offsite.sh push` copies the newest backup and whatever is missing from the last week. `offsite.sh list` shows what
is there. On a server the copy is made after every backup. The storage has to be one where the server can't change or delete anything.
With Cloudflare R2:

```sh
npx wrangler r2 bucket create <bucket> --jurisdiction eu
npx wrangler r2 bucket lock add <bucket> keep-30-days "" --retention-days 30 --jurisdiction eu
npx wrangler r2 bucket lifecycle add <bucket> delete-after-31-days "" --expire-days 31 --jurisdiction eu
```

Then create an account API token in the dashboard, with "Object Read & Write" for this one bucket. An "Admin" token
could remove the lock. The configuration for rclone goes into `offsite/rclone.conf` in the state folder:

```ini
[bucket]
type = s3
provider = Cloudflare
access_key_id = ...
secret_access_key = ...
endpoint = https://<account>.eu.r2.cloudflarestorage.com
region = auto
acl = private
no_check_bucket = true
# Debian 13's rclone asks for a version after each upload, which R2 refuses. offsite.sh compares anyway.
no_head = true

[offsite]
type = alias
remote = bucket:<bucket>
```

Check that the lock works before you rely on it: `rclone deletefile` has to fail with
`ObjectLockedByBucketPolicy`. The object you try it on then stays for 30 days.

## Rehearse a restore

```sh
infra/scripts/restore.sh .lab/backups/<generation>
```

This creates the project `giteon-restore`, compares it with the original, and prints a report that ends in
`"identical and healthy"`. It stops as soon as the copy differs from the original, and never touches the
running lab. If the report lists `warnings`, the original already had those problems.

To rehearse with a server's backup, get it from the other storage:

```sh
export GITEON_OFFSITE_CONFIG=<private folder>/offsite/rclone.conf GITEON_BACKUP_KEYS_DIR=<private folder>/backup-keys
infra/scripts/offsite.sh list
infra/scripts/offsite.sh fetch <generation> .lab/fetched
infra/scripts/restore.sh .lab/fetched/<generation>
```

The copy then runs with the server's real secrets.

Remove the copy when you are done:

```sh
GITEON_PROJECT=giteon-restore GITEON_EDGE=off EDGE_SUBNET=172.30.11.0/24 \
  EDGE_DYNAMIC_RANGE=172.30.11.128/25 EDGE_PROXY_IP=172.30.11.2 infra/scripts/lab.sh destroy --yes
```

Then delete `.lab/giteon-restore`, which holds a copy of the secrets.

## After a real loss

Not rehearsed on a real server yet. The order matters:

1. **Save the copies.** The storage deletes the oldest one every day, and after a break-in that may be the last
   good one. Remove that rule, then revoke the server's access key in the Cloudflare dashboard.

   ```sh
   npx wrangler r2 bucket lifecycle remove <bucket> --name delete-after-31-days --jurisdiction eu
   ```

2. Stop the damaged instance and keep it off the network. Two live copies of one forge would diverge.
3. Get to the copies. If the configuration for rclone is lost too, make a new access key that can only read, and
   write the file as shown above. Then `offsite.sh list` and `offsite.sh fetch`. You also need the age key and
   `allowed_signers`.
4. Choose the newest backup from before the damage. After a break-in, that may not be the latest one. Trust the
   upload time in the list, not the name: whoever controls the server can sign a false backup with any date.
5. Restore on a clean, trusted machine, never on one that runs builds. The images must match the
   manifest; the script checks this. Upgrade afterwards.
6. Check the report. Sign in, clone a repository, open an issue.
7. After a break-in, replace every secret and token before anyone connects.
8. With the owner's approval, start it with its edge and point DNS at it. SSH host keys are part of the
   backup, so clients see no warning.
