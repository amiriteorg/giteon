# A server

[ADR 0000](../adr/0000-architecture-trust-hosting.md) says what the server needs first. The playbook is
written for Debian 13. Unless told otherwise, it installs everything **closed to the internet**: ports are published on a private
address only, and a firewall rule refuses every connection to a container that doesn't come through the private
network. The host itself needs an nftables input chain with the policy drop; the playbook stops without one.

Every run needs the owner's approval, and so does opening the ports.

## Prepare, on your own machine

1. Make a private folder outside the repository:

   | File | Content |
   |---|---|
   | `backup-keys/` | The keys from step 2 |
   | `offsite/rclone.conf` | The storage for copies of the backups; see [Backup and restore](backup-and-restore.md) |
   | `alerting/webhook_url`, `heartbeat_url`, `key` | See [Alerts](alerts.md) |

2. Make the backup keys. Debian 13 has age 1.2, which can't use the kind that age 1.4 makes by default, so the
   first command asks for the classic kind:

   ```sh
   cd <folder> && mkdir -m 700 backup-keys
   age-keygen -pq=false -o backup-keys/age-identity.txt
   age-keygen -y backup-keys/age-identity.txt >backup-keys/recipients.txt
   GITEON_BACKUP_KEYS_DIR=$PWD/backup-keys <repository>/infra/scripts/backup.sh keys   # adds the signing key
   ```

3. **Keep a second copy of `backup-keys/age-identity.txt` and `allowed_signers`,** in a password manager for
   example. Without the first, no backup can be opened, and the playbook never copies it to the server. The second
   is not secret, but a restore needs it. If this machine is lost too, the way to the copies is the Cloudflare
   account, so its password and recovery codes and the bucket's name have to be somewhere else as well.
4. Copy `infra/ansible/inventory.example.yml` to `inventory.yml` and fill it in.

## Install or update

```sh
ansible-playbook -i infra/ansible/inventory.yml --ask-become-pass infra/ansible/playbooks/server.yml \
  -e giteon_version=<full commit>
```

Take a backup before an update: Forgejo can't go back to an older version. Afterwards, check from a machine
outside the private network that the public address answers on none of these ports.

On the server, `giteon <script>` runs a script from `infra/scripts` with the server's settings:

```sh
giteon lab status
giteon lab alert              # a test alert, by email
giteon lab admin yourname     # prints a one-time password; people only
systemctl start giteon-backup # backup and copy; also runs every day at 03:30
giteon offsite list           # the backups that have a copy off the server
```

After a restart of the server, `giteon.service` brings everything up again, also if a backup was interrupted.

Leave the forge's account `giteon` alone. People can sign in to Giteon because it exists
([ADR 0006](../adr/0006-sign-in.md)). If a person or an organization already has that name, set `giteon_forge_account`
in `inventory.yml` to another.

If somebody may have copied Giteon's secrets, its database or a person's tokens:

1. Run `giteon lab sign-out-everybody --yes`. It takes about a minute. Giteon and the forge are away for that time, and
   everybody has to sign in to Giteon again. Whoever administrates a repository that Giteon follows has to have it
   followed again. If the command stops with an error, follow the message and run it again.
2. What somebody did with a stolen token stays. In each repository that its owner may write to, look for deploy keys,
   webhooks, collaborators and commits that nobody knows.
3. A server that somebody else controlled needs more: build a new one from a backup.

Settings are in `/etc/giteon/giteon.env`. Data, secrets and backups are in `/var/lib/giteon`, which only root
can open.

## Open it to the internet

This needs the owner's approval of its own. Then:

1. Point both names to the server's public IPv4 address. At Cloudflare, choose "DNS only", because its proxy would
   get in the way of the certificate, HTTP/3 and Git over SSH. Don't add an IPv6 address.
2. If the provider has a firewall too, open TCP 80 and 443, UDP 443 and the Git SSH port there.
3. In `inventory.yml`, set `giteon_open: true` and `giteon_public_address`, and run the playbook. It stops before
   any change if a name leads elsewhere. Its last step waits for the certificates.
4. If that step fails, `giteon lab logs traefik` has the reason. Traefik doesn't ask again by itself: after the
   repair, run `giteon lab compose restart traefik`. Let's Encrypt accepts about five failures an hour.
5. From another network, check that `curl --http3-only https://<name>/healthz` works, and that no other port answers.
   Then set up the [check from outside](alerts.md).

To close it again, set `giteon_open: false` and run the playbook. Connections that are open end only when Giteon
restarts, near the end of the run. If the run fails before that, `giteon lab down` ends them.

## Limits

- While it is closed, the certificate comes from a private authority. It lasts 60 days, and only a run of the
  playbook, or `giteon lab up`, replaces it. An open server renews its public ones by itself. Either way, an alert
  comes 14 days before one ends.
- Public certificates are not in the backup. A new server gets new ones.
- Backups on the server itself are never deleted ([ADR 0003](../adr/0003-backup-format.md)).
- Debian's updates install themselves, Docker's don't: `apt upgrade` does that. A new major version of Docker
  restarts the containers.
- HTTP/3 doesn't work through Tailscale, because Traefik's first packets are larger than its limit of 1280 bytes.
  Clients fall back to HTTP/2.
