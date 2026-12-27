# Backup and restore of the state

For the NAS administrator. How Open S3 for Q backs up its own state, how to check that a backup
opens, and how to bring the state back after it is lost.

The code is in `internal/backup/backup.go`, `cmd/open-s3-for-q/main.go`, `internal/admin` and
`qpkg/shared/open-s3-for-q.sh`. The restore steps are run off the NAS by
`TestBackupRestoresTheState` (`cmd/open-s3-for-q/backup_test.go`). They are not yet tried on a
NAS. Seen on a QuTS hero NAS on 2026-11-15: its `tar` is GNU tar 1.22, `/sbin/curl -s
http://127.0.0.1:7071/readyz` prints `ok`, and the `getcfg` command in the troubleshooting table
(section 9) prints the install path. Commands of the `age` program are from its README and source
(v1.3.2), not run.

## 1. What a backup is

The state is the app's own folder: every S3 key with its secret, the spaces, the buckets, the
root key, the HTTPS certificate and the activity log. It is in no share. The service script puts
it at `<install volume>/.open-s3-for-q`, beside the `.qpkg` folder. The Backup page in the console
shows the path as **State folder**. This doc calls it that.

A backup holds:

| In it | Not in it |
|---|---|
| `registry.json`: users' keys and secrets, spaces, buckets, the backup setting | Objects. They are files in the shares; back the shares up as you do now |
| `root-key.env`: the app's own root key | `buckets/`: links to the bucket folders, made again at every start |
| `tls/cert.pem`, `tls/key.pem`: the HTTPS certificate and its key | Temp files of a write in progress, and links |
| `activity.jsonl`: the Activity page | The log. It is in the package folder |
| `last-used.json`: when each key was last used | |

Each backup is one file, `open-s3-for-q-state-<time>.tar.age`, a tar encrypted with
[age](https://age-encryption.org) and the password you set. The time is UTC, for example
`open-s3-for-q-state-20261115T140501Z.tar.age` is 2026-11-15 14:05:01 UTC.

- **Where:** the folder you pick on the Backup page, in a share. Not the State folder, and not in
  a bucket's folder, where the backups would be served over S3. Your off-NAS copy (another NAS
  that pulls the share, for example) takes it from there.
- **When:** at each start of the app, after every change saved in the console, and every 24 hours.
  A backup that wrote no file, for example because the share was not mounted yet, is tried again
  every 30 seconds.
- **How many:** the newest 1 to 365 (30 unless you change it), and the last one of each day for the
  same number of days, so that a day with many changes does not push out the days before it. With
  30, that is at most 59 files. Days are in UTC, and one without a backup does not count. Older
  files of that name in the folder are deleted, and so are the hidden temp files of backups that were stopped midway. Other
  files there are not touched.
- **Who can read it:** everyone who can read the share (mode `0644`). It is encrypted; the account
  that copies the share off the NAS must be able to read it.
- **Inside:** every file and folder is owned by root (uid and gid 0) and keeps its mode: `0600`
  for files and `0700` for folders, as the service makes them. `sudo tar -x -p` restores both.

The password is stored in the State folder too (readable by root only), so the app can encrypt
without you. It is never shown again: not in the console, the API, the log or Activity.

## 2. Before you need it

Do this once, when you set the backup up.

1. **Keep the password in your password manager.** Without it no backup can be opened, and it
   cannot be read back from the NAS.
2. **Install `age` on your own computer.** Not on the NAS: the restore decrypts on your computer.

   | System | Command |
   |---|---|
   | Debian 12 or later, Ubuntu 22.04 or later | `sudo apt install age` |
   | macOS (Homebrew) | `brew install age` |
   | Windows | `winget install --id FiloSottile.age` |

   Others are listed in the [age README](https://github.com/FiloSottile/age#installation).
3. **Rehearse, two minutes.** Copy the newest backup from the backup folder to your computer (over
   SMB, or from your off-NAS copy), then:

   ```sh
   age -d open-s3-for-q-state-20261115T140501Z.tar.age | tar -tv
   ```

   `age` asks `Enter passphrase:`. Type the password. The listing shows `registry.json`,
   `root-key.env`, `tls/`, `tls/cert.pem`, `tls/key.pem`, `activity.jsonl` and `last-used.json`,
   owned by root. Nothing is written to disk. On Windows, run it where `tar` is (Windows 10 and
   later have one; inferred, not tried).

## 3. Which backup to restore

The newest, usually: the last in the folder when sorted by name, since the name is the time.

To undo a bad change, take the last backup made before it. The Activity page says when each
change was made, in the NAS's time zone; the backup names are UTC. A backup is written right after
every change, so the backup just before the bad change's own backup has the state before it. Many
later changes may have pushed that one out. The last one left from before the change is then from an
earlier day (UTC).

## 4. Restore: the app is installed, its state is damaged or a change went wrong

You need: the backup file and `age` on your computer, the password, and SSH to the NAS with an
administrator account that can use `sudo`.

1. **Read the State folder** on the console's Backup page. Write it down. Below it is
   `<State folder>`; put your path there, in quotes.
2. **Decrypt on your computer:**

   ```sh
   age -d -o state.tar open-s3-for-q-state-20261115T140501Z.tar.age
   scp state.tar <admin user>@<nas>:
   ```

   `age` asks for the password. `-o` writes the file; on Windows it is safer than a `>`
   redirection, which PowerShell can change (`age` itself warns when a file looks changed by
   PowerShell redirection). `state.tar`
   holds every secret in plain form. Delete it from both machines at the end (step 7).
3. **Stop the app** in App Center.
4. **Move the current State folder aside.** Never delete it: it is your way back (section 10).

   ```sh
   ssh -t <admin user>@<nas>
   sudo mv "<State folder>" "<State folder>.broken-$(date +%Y%m%d)"
   ```

5. **Extract** into a new, empty State folder:

   ```sh
   sudo mkdir -m 700 "<State folder>"
   sudo tar -x -p -C "<State folder>" -f ~/state.tar
   sudo ls -la "<State folder>"
   ```

   The listing shows the files of section 1, owned by root, `-rw-------`.
6. **Start the app** in App Center.
7. **Delete `state.tar`** on the NAS (`rm ~/state.tar`) and on your computer.
8. Check it, as in section 7.

If your account has no home folder on the NAS, copy to `/tmp` instead and use `/tmp/state.tar`
(inferred: the NAS keeps `/tmp` in memory, and it is small; a state is a few hundred KB).

## 5. Restore: a new NAS, or the app reinstalled

1. Install the `.qpkg` from the release in App Center, and start it.
2. Open the console once. Read the **State folder** on the Backup page: on a new NAS it may be on
   another volume than before. The app has made a fresh state there, with a new root key and a new
   certificate; the restore replaces both.
3. Do sections 4.2 to 4.8. The folder you move aside in 4.4 is that fresh state.

**The shares must be back first.** A bucket is a folder in a share, and the restored state names
it by the share's path. A bucket whose folder is not there is not served: the Buckets page shows it
with the badge **Not served** and the reason `its folder <path> is missing`, and Activity records
`Bucket <name> is not served: its folder <path> is missing.` To fix it:

- bring the share back at the same path (restore it, or make it with the same name on the same
  volume), then press **Retry** on the Buckets page; or
- if the files are now somewhere else: remove the bucket in its panel (its files are not touched),
  register the new share as a space with the same users (under another name, or remove the old space
  first, once it has no buckets), and create the bucket on its folder with the same name. Keys with
  access to every bucket of their spaces keep working. A key limited to named buckets has lost this
  one: give it again with **Access** on the key's row.

## 6. What the extract command does

`sudo tar -x -p -C "<State folder>" -f ~/state.tar`:

- `-x -f ~/state.tar`: extract that file.
- `-C "<State folder>"`: into the State folder. The names in the backup are relative
  (`registry.json`, `tls/key.pem`), so nothing goes anywhere else.
- `-p` and `sudo`: keep the modes and give the files to root, as stored. The service runs as root
  and reads them as root; others must not read them.

## 7. After the start: check

- **Console:** Users and keys lists the same users and keys, Spaces the same spaces, Buckets the
  same buckets with the badge **Served**. Overview says how many buckets are served.
- **Ready:** over SSH on the NAS, `/sbin/curl -s http://127.0.0.1:7071/readyz` prints `ok`.
  Otherwise it lists each bucket that is not served, and why.
- **A client:** one S3 client lists its bucket with its usual key.
- **The certificate is the old one,** so clients that trust it keep working. Compare the
  fingerprint the NAS serves with the one you had:

  ```sh
  openssl s_client -connect <nas>:7070 </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256
  ```

- **Backup page:** shows the restored setting (folder, number kept), and **Last backup** turns to
  **Written** with a new file: the start writes one. On the metrics port,
  `http://<nas>:7072/metrics`, `os3q_backup_last_success_timestamp_seconds` is no longer 0.

## 8. Things to know

- **Keys revoked after the backup was made are back.** Revoke them again: on the Users and keys
  page open the user, then Revoke key on the key's row.
- **Keys made after the backup are missing.** Create them again, and give the new key to those
  clients.
- **Spaces, buckets and users changed after the backup** are as they were in the backup. Activity
  shows the old history too.
- **The root key and the certificate come back.** Nothing outside the app uses the root key.
- **A backup belongs with the version that made it, or a newer one.** Since key access levels, the
  registry keeps its keys in a form 0.4.0 cannot read: on 0.4.0 the app does not start, rather than
  give a limited key full access. To go back to 0.4.0, restore a backup made before the upgrade.
- **The backup setting comes back,** with its password. Change it on the Backup page if that
  password is the reason for the restore.

## 9. Troubleshooting

| You see | Why | Do |
|---|---|---|
| `age: error: incorrect passphrase` | Another password, or a typing error | Type it again; check which password the backup was made with (a change on the Backup page applies to backups after it) |
| `age: error: the file is not passphrase-encrypted, identities are required` | The file is not one of these backups | Check the file name and folder |
| `tar: <State folder>: Cannot open: No such file or directory` (wording varies by tar) | The folder was moved aside and not made again, or the path has a typo | `sudo mkdir -m 700 "<State folder>"`, and compare the path with the Backup page |
| The app does not start | Read its log: `<install path>/log/open-s3-for-q.log`, where the install path is `/sbin/getcfg open-s3-for-q Install_Path -f /etc/config/qpkg.conf` | A file the start needs is missing or unreadable: run section 4.5 again, or roll back (section 10) |
| A bucket is **Not served**, with a reason | Its share or folder is not where the backup says | Section 5, "The shares must be back first" |
| Clients get certificate errors | The certificate is not the one they trust: the backup's differs from the one before it | Give the clients the NAS's certificate again ([architecture.md](architecture.md) §9), or restore the backup whose certificate they trust |

## 10. Undo a restore

1. Stop the app in App Center.
2. Move the restored folder aside, and the old one back:

   ```sh
   sudo mv "<State folder>" "<State folder>.restored-$(date +%Y%m%d)"
   sudo mv "<State folder>.broken-<date>" "<State folder>"
   ```

3. Start the app in App Center.

When the restore is good, delete the `.broken-<date>` folder (`sudo rm -r`): it holds every secret
of the state before.
