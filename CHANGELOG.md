# Changelog

All notable changes to this project are written here. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). Before 1.0, a minor version may change
behavior.

## [Unreleased]

### Fixed

- Buckets shown for one space stay so when a bucket's panel or Create bucket is closed, and after
  Retry or Remove bucket. The filter was lost.
- Activity says what the backup keeps as the Backup page does. It said only "keeping 30", without the
  last backup of each day. Entries written before stay as they are.

## [0.6.2] - 2026-12-27

### Changed

- The backup also keeps the last one of each day, for as many days as backups are kept. Before, only
  the newest were kept, so one hour with many changes could push out a month of daily backups. The
  folder can hold up to twice as many files.

### Fixed

- The App Center feed says that the volume can be picked, so that App Center asks for it at an
  install from the store on a NAS with more than one. It also has the date of the version.
- Enter in a filter inside a panel sent the form around it: in Register space it registered the space,
  and in a space's panel it saved the users. It does nothing now.
- In a space's panel, the first click on Add after a search did nothing.
- Tab stays in an open panel. It went on into the page under it.
- A long bucket name wraps in the panels. It ran out of them.

## [0.6.1] - 2026-12-27

### Changed

- Overview shows what needs attention above the storage, its address cards are smaller, and both have
  the same layout in a small window.
- Create bucket starts on a new folder, named after the bucket. It started on the first folder in the
  space, whatever that held.

### Fixed

- After an update, the console could show the new page with the old version's styles, with huge icons
  and a broken sidebar, when the browser went back to it or restored its tab.
- Copy also copies when the console is open over plain HTTP. It only selected the text.
- In Create key and Access, setting a level for all or for one bucket also picks that choice. Without
  it, a key meant to be read only in one bucket could read and write in all of them.
- A panel no longer has scroll bars beside it, and its labels no longer touch their lists. An access
  key fits on one line in the user's panel.

## [0.6.0] - 2026-12-27

### Added

- The HTTPS address card on Overview downloads the certificate, as the CA bundle a client needs, so
  it no longer has to be copied off the NAS over ssh. Overview shows the Prometheus metrics address
  when metrics are on.
- Each release has a signed attestation that this repository's release workflow built the package,
  and from which commit. The README says how to check it.
- A guide to move clients from another S3 store one at a time, with a way back
  ([docs/migration.md](docs/migration.md)).

### Changed

- The console has a new look: slate surfaces, cobalt actions, and the Mulish, Instrument Sans and
  Source Code Pro fonts in place of IBM Plex. Panels open as wide modals in the middle of the window
  instead of sliding in from the right. Every page, form and link works as before.
- Lists sit in cards with their count and search, icons come from Material Symbols, and a
  confirm shows what stops in a red banner. The bucket list shows each folder under its bucket's name.
- Overview shows each S3 address in a card with what a client needs, and the last backup; the first
  run says nothing is served yet. Spaces shows its buckets' state, panels carry icons, and the
  version is at the foot of the navigation.
- The API refuses `PUT /api/v1/keys/{access_key}/off` without `off`, and
  `PUT /api/v1/spaces/{name}/users` without `users`, with 400. Such a request turned the key on, or
  took every user off the space. `"off": false` and `"users": []` still do.
- Embedded versitygw is `v1.12.1-0.20261222183717-6f58b3727b49` (main), for the fix of
  `UploadPartCopy` below.

### Fixed

- The Access panel of a key opens with the keyboard on the choice in effect, as the other forms open on
  their first field.
- An object put together from ranges of another object (`UploadPartCopy`), in an upload that names
  the checksum algorithm its source has, gets its own checksum and ETag
  ([versitygw #2729](https://github.com/versity/versitygw/issues/2729)). It got wrong ones, made
  from the source's checksum: the bytes were right, but a client that checks them, as the AWS SDKs
  do, refused the download. From a source that was a multipart upload with a checksum of its parts'
  checksums, the copy was refused. Copies that name no algorithm, as a container registry's, were
  always right. An object stored with a wrong checksum keeps it: copy it to a new key to get a right
  one.
- A state folder that is a link to another folder is backed up. The backups of one were empty, were
  reported as written, and replaced the older ones. A backup that would hold no registry now fails.
- Change backup no longer moves the backup to another folder while the saved one is missing. The
  form keeps the saved folder, marked "not there now", and saving it is refused until it is back.
- The server starts when the activity log cannot be shortened or repaired, as on a full volume. It
  stopped with an error, and served no bucket.
- A new key that is saved but not in effect yet says so in the New key panel. The panel covered the
  message, and the key looked fine.
- A bucket stays served when its folder takes no write and its owner and policy are already right.
  Both were written again at every start and change, and a refused write closed the bucket.
- A change made in the console while the server is stopping is applied. It failed, closed every
  bucket under the transfers still finishing, and left "not served" lines in Activity.
- An upload, a copy or the end of a multipart upload that is under way when the server stops is
  stored. The stop waited for it, but it was answered 500 and nothing was stored.
- A new secret key never starts with "-". The console's commands for `aws` and `mc` failed with
  such a key, about 1 in 64. If one of yours starts with "-", make a new key.
- Overview no longer says "All good" while the last backup failed or a space's share is away. It
  now lists the share under Needs attention.
- A backup that was written is no longer shown as "Failed" when only the clean-up of older ones
  after it failed. Backup and Overview say what happened.
- A second server started on the same state folder exits at once. It deleted the unfinished uploads
  of the one running before it noticed that the port was taken, and those uploads failed.
- The hourly clean-up of abandoned multipart uploads aborts all of them. It stopped after the
  first 1,000 in a bucket until the next hour.
- The parts of an upload whose abort was cut off by a kill are deleted at the next start. They
  stayed on disk for good.
- A bucket cannot get a name in the form of an IP address, such as `192.168.1.10`, any more. The
  console accepted it, but every S3 request to the bucket was refused.
- A `registry.json` written by hand whose keys lack `access_key`, or have one that differs from
  the ID they are listed under, stops the start, with a message. The file was accepted, and the
  next change saved only one of those that lack it.
- Requests signed with a user's key no longer wait while a change in the console is written to disk.
- A bucket whose link in the state folder was deleted by hand is served again after 30 seconds. It
  stayed closed until a restart.
- An upload that is under way while its bucket is closed and opened again is stored. The repair at
  the opening deleted its temporary file, and the client got an error.
- The server refuses a word on its command line that is no flag. Every flag after one was ignored,
  so `-tls-cert` behind it left S3 on plain HTTP. `-h` prints the flags and exits with 0, and a
  wrong flag is reported once. The app's own start is not affected.
- A stop closes the plain HTTP port together with the HTTPS one. The plain port took new requests
  until the transfers on the other had ended, and the stop could take 20 seconds in place of 10.
- `/healthz` and `/readyz` answer 503 until the S3 ports are open. They said "ok" before, so a start
  that was about to fail, on a port already taken for example, could look healthy.
- A start that cannot write the PID file, as on a full disk, stops the server it started. The server
  went on running, and no stop found it.
- A start gives up after 60 seconds by the clock when the server takes connections and does not
  answer; it could take over two minutes. The package now gives a start 100 seconds, which covers
  the wait and the stop after it.
- The service's start fails when another server already answers on the console's port. App Center
  showed the app as running while the new server had ended.
- A start at boot and one from App Center wait for each other. The script runs under two names
  there, and a run under one took away the lock of the other.
- The package's `THIRD_PARTY_NOTICES` also has the licenses of code that a module copied from another
  project, which are in a folder below the module's top. Three copyright holders were missing.
- A failure of the state folder is answered as the server's (500). Registering a space, creating a
  bucket and setting up the backup answered 400, as if the request were wrong.
- A bucket's panel no longer counts a key that is turned off as one that reaches the bucket.
- When the NAS cannot list its shares or its user accounts, the console says so in a sentence. It
  showed the error of the program behind it as it was.
- Adding a NAS user to several spaces saves them all in one change, or none. A save that failed on a
  later space left the ones before it saved, but not in effect and not in Activity.
- Activity names only the spaces a NAS user was not on before. It also named the ones the user was
  already on.
- Change backup no longer ignores what is typed in "Password again" while "Password" is empty. It
  said "Backup saved." and kept the old password.
- A key's "Created" date is in local time, like "Last used" beside it. It was in UTC, so a key could
  look used the day before it was made.
- Create key marks the "Label" field as wrong only when the label is. It did so for every refusal,
  such as an access choice with no bucket.
- When "Turn off" or "Turn on" of a key fails, the user's panel stays open and says why. It closed,
  and the reason was on the page behind it.
- "Dismiss" on a message closes only the message. It also closed the panel under it.
- After a change of the backup folder, the Backup page shows the full path of the last backup's
  file. It showed the file of the old folder beside the new folder.
- The browser loads the console's styles, script and fonts once, not on every page: about 173 KB. It
  still asks on every page whether they changed, so an upgrade's files are used at once.
- The searches and filters match an item's name, and the path under it. They also matched buttons and
  states, some of them hidden, so "ad" kept every user under "Add a user". A search no longer finds a
  row by its other columns, such as a bucket by its state or its space's users.
- Buckets says "No buckets in this space" when the space picked has none. It said that nothing
  matches the search, with nothing searched.
- Escape in a search or filter field that has text clears the text. In a panel it closed the panel,
  and what was ticked was lost. In an empty field it still closes the panel.
- Overview no longer scrolls sideways in a window narrower than about 450 px.
- The console shows the version of the release, such as `v0.6.0`. It showed
  `v0.0.0-20261219162812-7a05287a1065` for 0.5.5: a date and a commit.

## [0.5.5] - 2026-12-19

### Changed

- App Center listing: the detail page now shows a console screenshot, the banner, and a fuller
  description that names the unsigned-app setting. The package itself is unchanged from 0.5.4.

## [0.5.4] - 2026-12-19

### Changed

- Bump embedded versitygw to `v1.12.1-0.20261216214628-dc39607ff57e` (main). This picks up the
  upstream pull requests we merged — accelerated CRC64NVME checksums (#2724) and the TLS
  response-body write buffer (#2727) — and their follow-up (#2777), which makes that buffer
  size configurable. Its default is now 1 MiB; we keep 256 KiB per download to hold the
  memory profile we measured on the NAS.

## [0.5.3] - 2026-12-13

## [0.5.2] - 2026-12-13

### Added

- An App Center repository feed: add
  `https://raw.githubusercontent.com/davidallada/open-s3-for-q/main/repository.xml` in App
  Center to install the app and get each release as an update.

### Fixed

- A backup that was written but whose folder could not be synced afterwards is now reported by
  name, with the error. Before, it counted as failed, so a new full backup was asked for every
  30 seconds and older backups were never deleted.
- A bucket can no longer be registered on a space's own folder by giving the folder as `.`, `./`
  or `a/..`. An empty folder was already refused.
- The console shows sizes just under a unit boundary with the larger unit: 999,999 bytes is
  "1.0 MB", not "1000 KB".
- A Copy button clicked twice in quick succession goes back to "Copy" instead of staying on
  "Copied".
- The message after revoking a key without a label names it by the first 4 characters of its
  access key, like every other key message, instead of the whole key.
- The bucket panel no longer says every user of the space can write the bucket: a key may be
  limited to read only.

### Changed

- The console looks up a space's folder only on the pages that show its usage (Overview and
  Spaces).
- A release is published only from a commit that is on `main` and passed CI there.
- A new app icon.

## [0.5.1]

### Changed

- Updated the embedded S3 server ([versitygw](https://github.com/versity/versitygw)) from `v1.11.0`
  to `v1.12.1-0.20261211235622-061dc711f1d3`:
  - CRC64NVME checksums now use the accelerated implementation, speeding up writes and copies.
  - Response bodies sent over HTTPS now stream through a pooled 256 KiB buffer instead of 8 KiB
    chunks, speeding up TLS reads without adding idle connection memory.
- Built with Go 1.27.5 (standard library security fixes).

### Security

- Object keys that resolve through a symlink leading outside the bucket directory (or a symlink
  loop) are now rejected with `AccessDenied` and omitted from listings.

## [0.5.0]

### Added

- Access levels per key and bucket. A key has read and write, or read only, in every bucket of its
  user's spaces; or a level in each bucket it names, and no access to the others; or no bucket at
  all. Read only lists and reads objects; read and write also writes, overwrites and deletes them.
  Every other bucket refuses the key, and ListBuckets shows it only its own. Choose it in Create
  key, change it later from the key's row (Access), or set `access` in `POST /api/v1/keys` and
  `PUT /api/v1/keys/{access_key}/access`. Every key made before keeps read and write in every
  bucket of its user's spaces. A removed bucket, or a user taken off a space, is taken off the
  keys, so a key left with none reaches none.
- A key can be turned off without revoking it, and turned on again: Turn off and Turn on on the
  key's row, or `PUT /api/v1/keys/{access_key}/off` with `{"off": true}` or `{"off": false}`. A key
  turned off keeps its secret and its access; a client that uses it gets `InvalidAccessKeyId`, and
  Last used still shows when one last tried.

### Changed

- The registry file keeps its keys in an object by access key, not a list. This version reads the
  old file; 0.4.0 cannot read the new one and does not start, so a downgrade cannot give a limited
  key full access. To go back to 0.4.0, restore a backup made before the upgrade
  ([docs/backup-and-restore.md](docs/backup-and-restore.md)).
- The API and the console answer `413` to a request body or form over 1 MiB, not `400`. The API
  also refuses a body with anything after its JSON object, with `400`.
- The log file's lines have a level (`INFO`, `WARN`, `ERROR`) and `key=value` fields, such as
  `bucket=` and `err=`, in place of free text. Anything that reads the log by its text sees the new
  form.

### Security

- S3 ACLs are turned off. Only the bucket policies made from the spaces and keys give access. Before,
  an ACL set with the root key could give a key a bucket outside its user's spaces. PutBucketAcl now
  answers `AccessControlListNotSupported`, and ACL headers on other requests are ignored.

## [0.4.0]

Initial baseline feature set.

### Added

- S3 server for a NAS with QuTS hero, packaged as an x86_64 QPKG. The S3 protocol is
  [versitygw](https://github.com/versity/versitygw), embedded in one static Go binary.
- Objects are plain files in NAS shares, with their metadata in `user.*` extended attributes, so
  the same data is reachable over SMB and NFS.
- Spaces and buckets: a space is a registered share with an access list of NAS users; a bucket is a
  folder in a space. The console registers an existing folder or makes a new one.
- NAS users as S3 identities: each access key belongs to a NAS user, reaches the buckets of the
  spaces that list that user, and writes files owned by that user. A key whose user is gone is
  refused.
- `CreateBucket` for a bucket the key may already use answers `BucketAlreadyOwnedByYou`, so clients
  that make sure their bucket exists at start work. Other bucket creation and deletion over S3 is
  refused; buckets are managed in the console.
- S3 over HTTPS on port 7070, with a self-signed certificate made at the first start and kept
  across upgrades, or your own; and over plain HTTP on port 7074 for clients that connect by IP.
  Both keep connections alive.
- An object's ETag is its checksum (`"CRC64NVME-<base64>"` when the client sends none), not an
  MD5, which makes writes about twice as fast. Clients must not compare an ETag with an MD5.
- Every upload is synced to disk before the answer. After a crash, uploads that were being
  completed are repaired before their bucket is served again.
- Multipart uploads with no new part for a day are aborted (`-abort-uploads-after`; `0` turns it
  off).
- A bucket whose folder is away (a share not mounted yet, or locked) is not served, and is tried
  again every 30 seconds; the others are still served. The console says why in plain words.
- Admin console in the NAS desktop, for NAS administrators only: overview, users and keys, spaces,
  buckets, activity, backup and about. A new key comes with ready-made settings for the AWS CLI,
  rclone, mc and environment variables, and its secret can be shown again, recorded in Activity.
- Password-encrypted backup of the app's state to a folder on a share: at start, after every
  change, and every 24 hours, keeping the newest 1 to 365. A backup that could not be written (its
  share not mounted yet) is tried again every 30 seconds. See
  [docs/backup-and-restore.md](docs/backup-and-restore.md).
- Prometheus metrics on port 7072 (`GET /metrics`): S3 requests, durations and bytes, aborted
  uploads, and the time of the last backup. `/healthz` and `/readyz` on the console's listener.
- CPU profiles of the running server for diagnosing a slow NAS (`-pprof-listen`, loopback only,
  off in the package).
- Uninstall keeps the state and never touches a share.
