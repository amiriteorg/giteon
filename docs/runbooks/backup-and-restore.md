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

## Rehearse a restore

```sh
infra/scripts/restore.sh .lab/backups/<generation>
```

This creates the project `giteon-restore`, compares it with the original, and prints a report that ends in
`"identical and healthy"`. It stops as soon as the copy differs from the original, and never touches the
running lab. If the report lists `warnings`, the original already had those problems.

To rehearse with a server's backup, copy its folder from `/var/lib/giteon/backups` to your machine and set
`GITEON_BACKUP_KEYS_DIR` to the folder that has the age key. The copy then runs with the server's real secrets.

Remove the copy when you are done:

```sh
GITEON_PROJECT=giteon-restore GITEON_EDGE=off EDGE_SUBNET=172.30.11.0/24 \
  EDGE_DYNAMIC_RANGE=172.30.11.128/25 EDGE_PROXY_IP=172.30.11.2 infra/scripts/lab.sh destroy --yes
```

Then delete `.lab/giteon-restore`, which holds a copy of the secrets.

## After a real loss

Not rehearsed on a real server yet. The order matters:

1. Stop the damaged instance and keep it off the network. Two live copies of one forge would diverge.
2. Choose the newest backup from before the damage. After a break-in, that may not be the latest one.
3. Restore on a clean, trusted machine, never on one that runs builds. The images must match the
   manifest; the script checks this. Upgrade afterwards.
4. Check the report. Sign in, clone a repository, open an issue.
5. After a break-in, replace every secret and token before anyone connects.
6. With the owner's approval, start it with its edge and point DNS at it. SSH host keys are part of the
   backup, so clients see no warning.
