# ADR 0003: Backups

**2026-12-30. Accepted.** Work package GIT-013.

## Decision

A backup is one generation of everything: both databases, all files, and the secrets that make them
usable. Forgejo and `giteond` stop while it is taken, because the database and the repositories match
only when nothing writes. Only one backup runs at a time, and one is not signed if either service was
started during the copy. Snapshots could shorten the pause later.

- **Encrypted with [age](https://age-encryption.org) before it reaches the disk.** The server holds only
  the public key. The private key stays offline, so a stolen server can't read old backups.
- **Signed manifest** (`ssh-keygen -Y`) with the hash of every file. A restore checks it first.
- **An inventory** with the row count and a hash of every table, every ref, every LFS object, and a hash over
  the content of all files. After a restore, and before the application starts, the same inventory is taken
  again and has to be identical.
- **Old problems don't stop a restore.** Once the copy equals the original, anything Git complains about was
  there before. The report lists it under `warnings`. Imported history often has malformed commits. This
  holds only because file contents are compared, not just names and sizes.
- **A restore never overwrites.** It goes into a new project without published ports or a route out, so
  the copy can't send webhooks or push to mirrors.

## The copy off the host

**A Cloudflare R2 bucket in the EU, with a [bucket lock](https://developers.cloudflare.com/r2/buckets/bucket-locks/)
of 30 days.** The lock refuses to delete or overwrite anything younger, whoever asks.

- The server's token may only read and write objects in this one bucket. Changing the lock takes an
  administrator's token, which never goes on a server.
- One generation a day. A lifecycle rule deletes it after 31 days. The docket's 7 daily, 4 weekly and 6
  monthly copies can follow when there is data worth keeping for months.
- Price on 2026-12-30: 10 GB free, then $0.0185 per GB and month. With 30 full copies kept, that is about
  $0.56 a month for each GB of forge data. Smaller daily steps are needed before the forge holds hundreds of GB.
- The private age key stays off the server, in two places. Without it, no copy can be opened.
- **Not covered:** whoever controls the Cloudflare account can remove the lock. The docket's second,
  separately controlled copy is still to do.

Tried on 2026-12-30 with the server's own key: overwriting and deleting a file were refused because of the lock,
adding and reading worked, and the bucket's rules and another bucket were out of reach. A backup was then restored
on another machine from the bucket and the offline keys alone.

`offsite.sh` makes the copy and compares it by checksum. An alert comes when the newest copy is older than 26 hours.

## Limits

- Writes are blocked while data is copied: about 15 seconds with a nearly empty lab, longer with real
  data. Every file is read twice in that time, once for the hash and once for the copy.
- The signing key is on the server, so someone who controls it can sign a false backup. Copies in
  storage the server can't change protect the older ones.
- After 31 days without a new backup, the storage is empty. The alerts come much earlier, but they come from the
  server. Someone who controls it unnoticed for 31 days can suppress them until no good copy is left. They can also
  add false backups, though not under an older upload time.
- Not built yet: deleting old generations on the server, and WAL archiving. A loss can cost up to a day of work.
