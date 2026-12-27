# Architecture

How Open S3 for Q is put together. Requirement IDs (R1, S2, …) refer to
[requirements.md](requirements.md).

## Decisions

The design rests on these. Each section below builds on them.

| # | Decision | Why |
|---|---|---|
| 1 | Objects are plain files in NAS shares. | The files stay readable and writable over SMB and NFS, files already in a folder are objects with no import, and the data never depends on this app to be read. |
| 2 | NAS storage and NAS-user identity are core, behind one platform adapter. | An S3 identity is a NAS user, so file ownership and account management are the NAS's own. Only the adapter knows it runs on a QNAP, so everything else is tested off the NAS. |
| 3 | One Go binary that embeds versitygw for the S3 layer. | We do not write or patch the S3 protocol or the file backend; a gap there goes upstream or behind versitygw's `backend.Backend` interface. A static Go binary does not depend on the NAS's old C library. |
| 4 | v1 permissions: an access list per space, each key with read only or read and write in the buckets of its user's spaces (all of them, or a level for each it names), and new files owned by the user. These are independent of QTS share and folder permissions, as QNAP's own WebDAV can be. | It is a model a NAS administrator already knows from shares. No client needs finer, kernel-enforced access per user. |
| 5 | v1 serves shares made in QTS; it does not make shares or datasets. | QTS documents no interface for an app to make them. |

## 1. One process

```
                 S3 clients                         NAS admin (browser)
                     │ :S3 port                            │ :admin port
┌────────────────────▼───────────────────────────────────▼───────────────┐
│ open-s3-for-q (one static Go binary, runs as root)                       │
│                                                                          │
│  versitygw, embedded (embedgw.RunVersityGW)        admin API + web UI    │
│   SigV4, checksums, multipart, S3 XML                    │               │
│        │                    │                            │               │
│        │ auth.IAMService    │ backend.Backend            │               │
│  ┌─────▼──────┐      ┌──────▼───────┐            ┌───────▼───────┐       │
│  │ identity   │      │ versitygw     │            │ registry      │       │
│  │ key → NAS  │◄─────┤ POSIX backend │◄───────────┤ spaces,       │       │
│  │ user → uid │      │ (unchanged)   │  bucket    │ buckets, keys │       │
│  └─────┬──────┘      └──────┬───────┘  links      └───────┬───────┘       │
│        │                    │                             │              │
│  ┌─────▼─────────────────────────────────────────────────▼───────┐      │
│  │ platform adapter (interface): users, groups, shares, events    │      │
│  │   qnap implementation            fake implementation (tests)   │      │
│  └────────────────────────────────────────────────────────────────┘      │
└──────────────────────────────┬───────────────────────────────────────────┘
                               ▼
      /share/<share>/<bucket dir>/<key>      plain files, metadata in user.* xattrs
```

We write the identity source, the registry, the platform adapter, the admin API and UI, and the
QPKG. We do not write or patch the S3 protocol or the file backend ([decision 3](#decisions)).

## 2. S3 layer

- versitygw runs in-process through `embedgw.RunVersityGW(ctx, backend, cfg)`, with its POSIX
  backend and `Config.IAMService` set to our identity source.
- The versitygw version is pinned in `go.mod`. A bump is its own PR and must pass the client tests.
  What this doc says about versitygw's code was read in `v1.12.1-0.20261216214628-dc39607ff57e`.
- On disk (versitygw's layout): object at `<bucket>/<key>`; metadata in
  `user.*` xattrs on the file; multipart parts under `<bucket>/.sgwtmp/multipart/…`, on the same
  dataset as the bucket. The shares have `xattr=on`.
- **ETags are checksums, not MD5s** (`DataIntegrityEtag`). An object's ETag is
  `"<ALGORITHM>-<checksum>"`: the checksum the client sent, or the CRC64NVME versitygw computes for
  every write that carries none (`putObject` and `UploadPartWithPostFunc` in
  `backend/posix/posix.go`). A
  multipart part's is `"CRC64NVME-<checksum>"`. S3 itself promises an MD5 only for some objects
  (not for multipart or SSE-KMS ones), so clients treat the ETag as an opaque version tag; one that
  compared it with its own MD5 would fail. Why: the MD5 for the ETag was 53% of the server's CPU
  in a 1 GiB PutObject, on one core, and with it gone a write is about twice as fast (measured
  before public release). `Content-MD5` is still verified when a client sends it. Objects written before keep
  their MD5 ETags.
- **`ForceNoTmpFile` is on** (versitygw's `--disableotmp` option). On QNAP's ZFS an
  `O_TMPFILE` file opens but then refuses xattrs and `linkat` (tested on QuTS hero h6.0.2); setting
  `ForceNoTmpFile` skips the `O_TMPFILE` path directly.
- **`ExcludeDirs` hides the NAS's own directories**, `@Recycle` and `@Recently-Snapshot`, which sit
  at the top of every share. They are never listed and no key may pass through them. The names come
  from the platform adapter (`ReservedDirs`).
- **`CopyObjectThreshold` must be set** (5 GiB, versitygw's command-line default). The embedded backend's
  zero value refuses every CopyObject and UploadPartCopy, although its doc comment says it defaults
  to 5 GiB.
- **Startup recovery (R13).** A kill during CompleteMultipartUpload leaves the upload directory
  renamed to `<uploadId>.<etag>.inprogress`; versitygw then answers a retried Complete with 200 while
  the object does not exist (upstream issue #2542). Before a
  bucket is served (at start, and when a closed bucket opens again, §8), we rename every
  `*.inprogress` directory under each bucket's `.sgwtmp` back to `<uploadId>` and delete orphaned
  temp files there. Tested by hand on the NAS: the retried Complete then produces the correct object. Remove this when upstream fixes the issue.
  A kill during AbortMultipartUpload leaves `<uploadId>.aborting`, which versitygw hides from
  listings and deletes only if a client aborts that upload again; we delete it at the same moment. Three rules keep the
  recovery itself safe (all tested):
  - If the object is already there and carries this upload's ID, the kill came after the object
    was published. The directory is then removed, not restored: restored, a late retry would write
    the old bytes over a newer object.
  - Recovery deletes as root in folders users can write to, so below the bucket's own link it
    follows no symlink.
  - A bucket can close and open again while a request that began before still runs. While any write
    to the bucket is under way its temp files stay, as does the upload a running Complete holds
    (`registeredBucketsOnly` in `internal/gateway/buckets.go` counts them).
- **Abandoned uploads are aborted (S2).** Once an hour a loop in our binary lists each served
  bucket's multipart uploads through the backend (`ListMultipartUploads`) and calls
  `AbortMultipartUpload` for each one that no part has reached for `-abort-uploads-after`, 24 h by
  default; `0` turns it off (`internal/gateway/abandoned.go`). Each abort is a log line with bucket,
  key, upload ID and age, and is counted in `/metrics` (§8). What the pinned posix backend does
  (`backend/posix`):
  - The listed `Initiated` is the upload directory's modification time (`ListMultipartUploads`), and
    every part is renamed into that directory when it lands (`tmpfile.fallbackLink`). So the age is
    the time since the last part, not since the start: an upload that is still being written is
    never old.
  - A Complete first renames the upload directory to its `.inprogress` name under the object's
    publish lock (`CompleteMultipartUploadWithCopy`); the listing skips that name and an abort no
    longer finds the directory (`AbortMultipartUpload`). The abort passes `IfMatchInitiatedTime`, so
    a part that lands between the listing and the abort makes it fail and the upload is kept.
  - An abort first renames the directory to `<uploadId>.aborting`. A part that finishes after that
    does not make the directory again (`setNoRecreateDir`) and fails with `NoSuchUpload`, as a
    Complete does. What is left is the same race an S3 client's own abort has: a part that lands
    between the abort's check of the time and that rename is removed with the upload (**inferred**
    from the code). It needs an upload idle for a day that comes back in that instant.

  Why a day: between two parts of a live upload a client waits at most one part's transfer, and
  even uploads of several GB took minutes in the client tests (measured before public release). A
  day is far above that and still keeps a day's leftovers at most.

## 3. Spaces and buckets (R1, R8)

- A **space** is a registered share: name, absolute path (resolved through the platform adapter),
  and an access list of NAS user names.
- A **bucket** is a folder in a space: bucket name, space, folder path relative to the share.
  Bucket names are unique across all spaces, because S3 clients address a bucket by name only.
- versitygw's POSIX backend has one root directory. Ours is a directory we own
  (`<state>/buckets/`) that holds one symlink per bucket, `<bucket> -> /share/<share>/<folder>`,
  with versitygw's bucket-links option on (`PosixOpts.BucketLinks`). Staging under `.sgwtmp` lands
  inside the link target, so on the bucket's dataset.
- The admin API registers a bucket only on a folder that, with links resolved, is inside its share,
  does not overlap another bucket's folder or the backup folder, and does not overlap the app's
  state directory, which holds every secret key. Two buckets on overlapping folders would share files across access lists,
  and each one's staging would be the other's objects. A space's name is one URL path segment.
- The console can also make the folder: one new folder named after the bucket, at the top of the
  space, made only if nothing has that name and removed again if the bucket is then refused. It is
  not chowned, so the share's inherited permissions decide who reaches it over SMB; S3 access does
  not depend on them. The JSON API registers only a folder that exists.
- Buckets are created and removed in the admin UI only. S3 `CreateBucket` and `DeleteBucket` are
  refused, since a bucket made over S3 would land in our state directory, not in a share. None of
  the clients in [requirements.md §2](requirements.md#2-clients) creates a bucket (tested before
  public release). One exception, for clients that make sure their bucket exists at start-up:
  `CreateBucket` for a served bucket the caller may use answers `BucketAlreadyOwnedByYou`, which
  they take as success, and creates nothing (`internal/gateway/buckets.go`).
- An access key belongs to one NAS user and names no space.

## 4. Identity and access (R6, R7, R9)

Per request: versitygw asks our `IAMService` for the account behind an access key ID. We look the key
up in the registry, resolve its NAS user through the platform adapter, and return access key, secret,
uid and primary gid. An unknown key, or a user that no longer resolves, is refused.

- **User lookup:** `getent passwd <name>` as a subprocess, a user found cached for 30 seconds,
  because a static binary cannot load the NSS modules that domain users need.
- **Chown needs root.** The service runs as root on the NAS. Not as root, the command turns chown
  off and logs it, because otherwise every write fails, the administrator's included: the root key
  has uid 0, and creating a bucket then tries to chown to 0.
- **The exact error value matters.** For an unknown key or a removed user, `GetUserAccount` must
  return `auth.ErrNoSuchUser` itself, not a wrapped error: the gateway compares with `==`
  (`VerifyV4Signature` in `s3api/middlewares/authentication.go`).
- **No cache in the gateway.** versitygw calls a custom `IAMService` once per request and does not
  cache it. The registry lookup is in memory; the `getent` cache above covers the
  rest.
- **Role `userplus`.** Users' keys get versitygw's role `userplus`, not `user`
  (`Service.account` in `internal/identity/identity.go`). For `user`, versitygw refuses `CreateBucket` before the
  backend runs; `userplus` lets the call reach our backend wrapper, which refuses every name but a
  served bucket the key may use (section 3). The check is `auth.VerifyCreateBucketAccess`, called
  from the `CreateBucket` controller (`s3api/controllers/bucket-put.go`), and the S3 path tests
  `RoleUserPlus` nowhere else. A versitygw bump must keep
  `TestUserCannotCreateABucket` green.
- **Ownership:** versitygw's chown option gives new files and directories the account's uid and gid.
- **Space access list and key access → S3 permission.** A user on a space's list may have keys for
  that space's buckets and no others. Each key has a level per bucket (`State.Level` in
  `internal/registry`): read only, or read and write, in every bucket of its user's spaces, or in
  each bucket it names. Delete comes with write, not on its own: versitygw checks an overwrite only
  as `s3:PutObject` (`ObjectUploadActions` in `auth/bucket_policy_actions.go`), so a key that writes can
  destroy data whatever else it lacks; and every client in requirements.md §2 deletes. A key's
  access only narrows the space list: it is refused if it names a bucket the user cannot reach,
  and a bucket removed, or a user taken off a space, is taken off its keys, so access never comes
  back by itself under a reused name. QTS share and folder permissions (read only, read/write,
  deny) are not read: QTS stores them in an undocumented `smb.conf` form, and a folder's ACL can
  narrow a bucket below its share's level, so copying the share's level would still be wrong per
  bucket. versitygw authorizes through bucket owner, ACLs, bucket policies
  and a global admin role, and it does not know about spaces. **Mechanism: a generated bucket
  policy**, rewritten when the list, a user's keys or a key's access change. It has one statement
  of read actions naming every key with a level in the bucket, and one of write actions naming
  the keys with read and write. The pinned source and a test program settled this:
  - A policy principal is the access key ID, and the gateway validates it through our
    `IAMService.ResolveAccounts`.
  - A backend wrapper does see the requester, but the gateway's own authorization runs first, so a
    wrapper can only refuse more. It cannot grant, so it cannot replace the policy.
  - The policy must list the object, multipart and listing actions. With `s3:*` a user could rewrite
    the policy or delete the bucket.
  - Every statement is evaluated, a Deny wins and any Allow grants (`BucketPolicy.decisionFor`); a
    Deny binds the bucket's owner too, except on the actions on the policy itself. Where no
    statement matches, the ACL decides, and it allows the owner everything (`verifyResourceAccess`).
    An ACL cannot separate the levels: its WRITE grants put and delete together
    (`aclActionPermissions` in `auth/acl.go`).
  - Read includes `s3:ListBucket`: HeadBucket is checked as it, and ListBuckets shows a bucket only
    to a key a policy grants it to by name (`auth.BucketVisibleTo`). A copy needs read on its source
    and write on its destination (`auth.VerifyObjectCopyAccess`).
  - versitygw validates a policy only when a client sends one (the `PutBucketPolicy` controller);
    ours are written directly, so `TestGeneratedPoliciesAreValid` holds them to the same rules.
  - `Config.ListBucketsScope = "accessible"`, so ListBuckets shows a user the buckets its policies
    grant. With the default, a user who owns no bucket gets an empty list.
  - Each bucket also needs an owner record (the xattr `user.acl`), which we set to the
    administrator's access key. The backend never lists a bucket without one to a user, whatever
    the scope and the policy say (`isBucketListed` in `backend/posix/posix.go`; found by the tests).
  - The actions of each level are `readActions` and `writeActions` in `internal/gateway/buckets.go`.
  - The policy lives in the xattr `user.policy` on the bucket's real folder. It is derived state: at
    start and after each change (§5) we read the owner and the policy, and write each one that is
    not byte for byte the wanted one or cannot be read. Because they outlive us on the folder, a
    bucket whose owner or policy is not the wanted one and cannot be written is closed (its link
    removed) and the change reported as failed; otherwise the folder would come back with the access an earlier run gave it.
- **Key store:** access keys and secrets live in the registry file, mode `0600`, owner root. SigV4
  needs the raw secret, so it cannot be hashed. We do not encrypt it with a key stored next to it,
  which would add code and no protection. Secrets are never logged. A NAS administrator sees one at
  creation, and again on request in the console (Show secret, a POST answered with `no-store`, never
  a page a GET loads); every request is recorded in Activity (R9).
- **Removed users:** a request with a key whose NAS user no longer resolves fails at lookup. The
  key stays in the registry until an administrator removes the user or revokes the key in the
  console.

### Access model rationale

Every access decision was evaluated against S3's and versitygw's permission system.

| Question | Chosen | Not chosen, and why |
|---|---|---|
| Who is an S3 identity | NAS users (decision 2) | App users with no NAS account: they need one service account to own every file (next row). App users with an optional link to a NAS user, several of them possibly linked to one shared owner account: the way forward if a NAS account per client becomes a problem, since it only adds to today's model |
| Who owns a file written over S3 | The writer's uid | One service account: versitygw makes files `0644` and folders `0755` (`defaultNewFilePerm`, `defaultNewDirPerm` in `backend/posix/posix.go`), so no SMB user but that account could change S3-written files unless the share's inherited ACLs allow it; this would break R1 |
| Where rights are checked | Bucket policies only, written from the registry | Identity policies through our own `auth.PolicyEvaluator`: ListBuckets must then use scope `owned` (`auth.ValidateListBucketsScope`), so every key would list every bucket or none, and `CreateBucket` would need an identity Allow (`auth.VerifyCreateBucketAccess`), breaking clients' start-up check. versitygw's IAM API service: one uid for every account (`IAMServiceStandalone.accountFor`), principals matched by ARN (`Principals.matchFor`), a second secrets store |
| How rights are given in bulk | Spaces with user lists; a new key reaches every bucket of its user's spaces unless limited | Grants per bucket, with or without spaces: least privilege by default, but a new console model and no client needs it. So a new bucket in a space reaches existing "every bucket" keys with no step. Groups: versitygw has none; no client |
| How much policy language an admin gets | Fixed levels per key per bucket | Admin-written statements: Allows from all statements are OR'd per action (`BucketPolicy.decisionFor`), so an added Allow could widen a key past its level and its space. If a client needs Deny, prefixes or conditions, add statements that may only narrow (Deny, or Allow limited to keys the bucket already grants) |

Decided with it:

- **ACLs are off** (`s3api.WithDisableACL` in `cmd/open-s3-for-q/main.go`).
  ACLs cannot express the levels (WRITE is Put and Delete together). On, an
  ACL grant added to the policies: one set with the admin key let a key list a bucket outside its
  spaces. Off, only the bucket's owner record still counts (`aclAllows` in `auth/acl.go`), and PutBucketAcl
  answers `AccessControlListNotSupported` (`TestACLsGiveNoAccess`).
- **Turning a key off without deleting it** is built. A key turned off keeps its secret and its
  access; the identity lookup refuses it as an unknown key (`auth.ErrNoSuchUser`, so the client
  gets `InvalidAccessKeyId`) until it is turned on. A client that still presents it still updates
  Last used, which tells the administrator a client has it. API:
  `PUT /api/v1/keys/{access_key}/off` with `{"off": true}` or `false`, and 400 without `off`;
  console: Turn off and Turn on on the key's row.
- **Prefix grants** only after a test with the clients (HeadBucket sends no prefix, and listing
  needs an `s3:prefix` condition).
- Public buckets, versioning and object lock stay out of scope (requirements §5). Block Public
  Access answers NotImplemented (its routes in `s3api/router.go`), so a generated policy never names the
  principal `"*"`.
- **The admin key is never given to a client:** it is the gateway's root, and root skips every
  policy (`authorizationApplies` in `auth/access-control.go`).
- **SMB cannot touch the policy xattr.** On QuTS hero h6.0.2, Samba 4.20.0 sets `ea support = No`
  globally and per share, so an SMB client can neither read nor set `user.*` xattrs, and a copy
  over SMB cannot carry a policy. No timer check is needed for SMB. A QTS setting that turns
  `ea support` on would reopen this (**inferred**). NFS is not checked: Linux's NFS 4.2 can expose
  `user.*` xattrs (**inferred**); the console marks shares writable over NFS.

## 5. Registry (state)

One JSON file in the QPKG's data directory, written by rename, mode `0600`: spaces, buckets,
access keys, settings. It holds a few dozen records, read into memory at start. The
bucket symlink directory and the generated bucket policies are derived from it and rebuilt at start.
One server at a time runs on the directory: it holds a lock (`flock`) on it from before the first
read until it ends, and a second one exits. The start repairs what a kill left in the buckets (§2),
which would break the uploads of a server still running.
Beside it in the same directory:

- `last-used.json`: when each access key was last used, to the minute, written at most once a
  minute and at shutdown. It is apart so that S3 traffic never rewrites the file with the secrets.
- `activity.jsonl`: the console's activity log, one JSON line per change or per bucket that stops
  or starts being served; at start, more than 2,000 entries are cut to the newest 1,000. When that
  write fails, as on a full volume, it is logged and the server starts.

### Backup

Off until an administrator sets it up on the console's Backup page (`internal/backup`, run from
`cmd/open-s3-for-q/main.go`). The setting is in the registry: folder, password, number to keep. The
password is a secret like the keys': the API's state and the pages leave it out.

- **What:** a tar of every file and folder of the state directory, owned by root with their modes,
  without the bucket links (`buckets/`), temp files and links, encrypted with
  [age](https://age-encryption.org) and the password (scrypt, age's default work factor). A state
  directory that is itself a link is followed. A backup that would hold no `registry.json` fails:
  no file is written and no older one is deleted.
- **When:** at start, after every change saved in the console or through the API, and every 24
  hours. One that wrote
  no file, as when the share is not mounted yet, is tried again every 30 seconds.
- **Where:** `<folder>/open-s3-for-q-state-<UTC 20060102T150405Z>.tar.age`, written as a hidden temp
  file, synced and renamed; mode `0644`, as it is ciphertext and the account that copies the share
  off the NAS must read it. The folder is in a share, outside the
  state directory and every bucket's folder.
- **Kept:** the newest N (1 to 365), and the last one of each of the newest N days with a backup, so
  that a burst of changes does not push out the history. Only the times in the names count (UTC),
  not the NAS's clock (`outdated` in `internal/backup/backup.go`).
- **Seen:** the last result on the Backup page, and `os3q_backup_last_success_timestamp_seconds` (§8).

How to check a backup and restore one: [backup-and-restore.md](backup-and-restore.md).

## 6. Platform adapter

One Go interface (`internal/platform/platform.go`), the only code that knows it runs on a QNAP. It
grows one method at a time, with the feature that first needs it. The QNAP implementation is
`internal/platform/qnap.go`:

| Method | QNAP implementation | Label |
|---|---|---|
| `LookupUser`: a user name to uid and gid | `getent passwd <name>`, each user found cached for 30 seconds; a name that does not resolve is asked again on the next call, and counts as a removed user. | used on the NAS for every S3 request; **not verified**: whether a *disabled* user also stops resolving |
| `AdminSession`: is this browser a logged-in NAS administrator (R11) | Run `/home/httpd/cgi-bin/authLogin.cgi` as a CGI child process with the browser's QTS session ID and `service=100`; accept only when the answer has both `authPassed` and `isAdmin`. No PAM and no vendor library, so it works from a static binary. | verified on QuTS hero h6.0.2. It works only as root: not as root the program answers "not passed" with an error message, which the adapter reports as an error. Not tried: the session of a non-administrator. |
| `ReservedDirs`: the NAS's own directories in a share | A fixed list: `@Recycle`, `@Recently-Snapshot` | verified on QuTS hero h6.0.2 |
| `WritableOverNFS`: can NFS clients write in a folder | `/etc/exports`: a line for the folder or a folder around it with `rw` for any client | verified on QuTS hero h6.0.2: the file is world-readable and has this form; used to warn in the console |
| `Shares`: the shares that may become spaces | The links in `/share` whose target is a folder of a volume, `<volume>_DATA/<folder>` | observed on QuTS hero h6.0.2 (`ls -l /share`). Observed on h6.0.3, 2026-12-25, on one NAS: all it finds is in the NAS's own list (`user_cmd -s`), which also has a Time Machine folder, cloud mounts and names with no link in `/share` |
| `Accounts`: the NAS users, for the console's user picker | The members of the group `everyone` (`getent group everyone`): `admin` and every account an administrator made. It can hold other accounts too, which the picker then offers | observed on QuTS hero h6.0.2. Observed on h6.0.3, 2026-12-25: 24 members where the NAS's own user list (`user_cmd -u`) has 22; the other two are a system account (uid 34) and an app's own account (uid 307). That domain users are not in it is **inferred** |
| `LANAddress`: the address S3 clients connect to | The source address of the default route | verified on QuTS hero h6.0.2 |

Outside the interface: `ServedByOtherS3App` (`internal/platform/others3app.go`) is a function
that reads the extended attribute `user.swift.account_conf` on a folder and on each folder around
it. The NAS vendor's own S3 app puts it on the directory of each share it serves, and the console
refuses a space in such a share. Tests set real extended attributes; Fake has no part in
it. `user.swift.metadata` is present on most shares and is not a sign.

Not built in the adapter: usage of a share through ZFS (S4; the console reads it with one `statfs`
of the share, §7) and events to the notification center (S5; only the service script writes events,
with `/sbin/log_tool`, §9).

A fake implementation with an in-memory user list lets everything else be developed and tested off
the NAS.

## 7. Admin API and UI (R11)

- A second listener, separate from S3. JSON API under `/api/v1`; the console is a set of
  server-rendered pages embedded in the binary (`internal/admin`). Its forms post to the console's
  own handlers. Where the API has the change, they call the same function, so it has one code path:
  register and remove a space, set its users, create and remove a bucket, create and revoke a key,
  change a key's access, turn it off and on.
  Only the console adds a user to several spaces at once, removes a user, sets up, changes and turns
  off the backup, shows a key's secret again, and retries the buckets that are not served. The pages
  work without JavaScript; a small script only makes them easier to use.
- `PUT /api/v1/spaces/{name}/users` takes the whole list, `{"users": ["alice"]}`; `[]` takes every
  user off. Without `users` it is refused with 400 and changes nothing.
- **Reached through the NAS's own web server** (the QTS app proxy). The listener is on
  `127.0.0.1`, plain HTTP, and everything is under the path `/open-s3-for-q`. The package asks QTS
  to pass that path on to us (`Use_Proxy`; QTS writes the rule itself in `/etc/app_proxy.conf`).
  So the page has the NAS's address and certificate, and App Center opens it as
  a window in the QTS desktop.
- **No login of its own.** A request counts as an administrator's when it carries the QTS
  session cookie, `NAS_SID` or `QTS_SSID`, of an administrator; the platform adapter asks the
  NAS on every request (§6), so a session that ended there has ended here. Requests from another
  site are refused (`http.CrossOriginProtection`, told by `X-Forwarded-Host` which host the
  browser asked for: its first entry, since each proxy on the way appends its own), and only the NAS's own origin may show the page in a frame.
- Verified on QuTS hero h6.0.2: QTS writes the proxy rule for the unsigned package,
  the browser's session cookie reaches the server through the proxy, and the page works in the
  QTS desktop window.
- Every change is saved to the registry first and then applied to the running gateway: the bucket
  links and each bucket's owner and policy are brought in line with the whole state, the same code that runs
  at start. Nothing needs a restart.
- There is no separate list of "users enabled for S3". A user is enabled by being on a space's
  access list and having a key.
- The pages: Overview; Users and keys (add a NAS user to spaces, remove one, create a key, choose
  or change its access, show its secret again, turn it off or on, revoke it); Spaces (register, access list, remove); Buckets (register a folder
  or make a new one, retry a closed one, remove); Activity; Backup (set up, change, turn off; §5);
  and About. Usage per space is shown, from one `statfs` of its share (S4). Not built: usage per
  bucket, and a settings screen; ports, TLS files and the abandoned-upload age are flags.

## 8. Observability (R14, S1)

`/healthz` (S3 is served) and `/readyz` (200 when the served buckets are the registry's; 503 with
one line per closed bucket and why, and per removed or moved bucket still served from its old folder)
on the admin listener, without login. Both are 503 until the S3 ports are open.

A bucket is closed, and the others still served, when its folder is away (share not mounted yet at
boot, or locked), when what a kill left in it cannot be repaired, or when its owner or policy is
not the wanted one and cannot be written. Closed buckets, and a removed or moved bucket whose link could not be removed,
are tried again every 30 seconds; the repair of §2 runs before a
bucket is linked, at start and at every reopening.

The process logs to `log/open-s3-for-q.log` in the package directory. At each start the
service script moves a log over 10 MiB aside and keeps that one old log.

CPU profiles are on a listener of their own, off unless `-pprof-listen <127.0.0.1:port>` is set:
Go's `net/http/pprof` index and CPU profile, plain HTTP, no login, loopback only because stacks
are not for the network. The package leaves it off; to profile the server on the NAS, set
`PPROF_ADDR="127.0.0.1:7075"` in `qpkg/shared/open-s3-for-q.sh`, restart, and during the slow
operation run `curl -o cpu.prof 'http://127.0.0.1:7075/debug/pprof/profile?seconds=20'` on the NAS.
A profile may take longer than the listener's 30 s write timeout, since `net/http/pprof` extends it
by the profile's length (tried off the NAS with 40 seconds, 2026-12-25). `go tool pprof -top cpu.prof`
reads it on any machine.

S1 metrics are on a third listener, plain HTTP, that serves only `GET /metrics` in Prometheus's
text format, with no login (it holds no secret). It is off unless `-metrics-listen <host:port>` is
set; the package sets `:7072`, so Prometheus reaches it over the network. The console's Overview
shows the address: at the host the flag names, or at the NAS's own address, like the S3 ones, when
it names none. The numbers come from one fiber middleware
(`internal/metrics`) that the S3 server runs before its routes (`embedgw.Config.S3Options`,
`s3api.WithMiddleware`). That middleware cannot see the S3 action: versitygw hands the
action only to a `metrics.Manager`, which `RunVersityGW` builds itself from StatsD settings
and takes none from the embedder, and its routes carry no name. So
requests are labelled by HTTP method and the kind of resource the path names; HEAD and GET of an
object are told apart, GetObject and GetObjectTagging are not. Labels per action need versitygw to
take a manager from the embedder (upstream). No label names a bucket, key or access key: they come
from unauthenticated requests and would make series without bound.

| Metric | Type | Labels |
|---|---|---|
| `os3q_s3_requests_total` | counter | `method`, `kind` (`service`, `bucket`, `object`), `code` (HTTP status; 500 for an error or panic) |
| `os3q_s3_request_duration_seconds` | histogram, 0.5 ms to 16 s | `method`, `kind` |
| `os3q_s3_request_body_bytes_total` | counter | `method`, `kind` |
| `os3q_s3_response_body_bytes_total` | counter | `method`, `kind` |
| `os3q_s3_abandoned_uploads_aborted_total` | counter | none: uploads aborted as abandoned (§2) |
| `os3q_backup_last_success_timestamp_seconds` | gauge | none: when a backup of the state was last written, in Unix seconds; 0 until one is since the start (§5) |

The duration ends when the response is ready to send; an object's body is streamed after it, so
for a large GET it is time to first byte. Bytes are what Content-Length states: the request's as
sent (with an aws-chunked upload that includes the chunk framing), the response's as declared, and
none for HEAD. The Go runtime's and the process's own metrics (`go_*`, `process_*`) are there too.

## 9. Packaging (R12)

- QPKG built with QDK, x86_64 only. One static binary, a service script and icons.
- The service script resolves the install path with `getcfg`, guards `start` with the `Enable` flag,
  recreates anything outside the QPKG directory on every `start`, and reports success once the admin
  listener's `/healthz` answers.
- State (registry, root key, certificate, activity) lives in `.open-s3-for-q` beside `.qpkg` on the
  install volume, in no share. The service script makes it at every start, not the install hook
  (`STATE` and `do_start` in `qpkg/shared/open-s3-for-q.sh`). Upgrades and uninstall keep it: uninstall deletes
  the package directory, with the logs, and never the state, a share or its contents; its event says
  where the state is and how to delete it (the script's `remove` case). The Backup page shows its path (§5).
- Ports are flags. The package uses `:7070` (S3, HTTPS), `:7074` (S3, plain HTTP),
  `127.0.0.1:7071` (admin) and `:7072` (metrics); change them in `qpkg/shared/open-s3-for-q.sh`.
- S3 on `:7070` is HTTPS only (S3 in the requirements). At a start where neither
  `<state>/tls/cert.pem` nor `<state>/tls/key.pem` exists, the script makes a self-signed pair
  with `/usr/bin/openssl`: EC P-256, 10 years, CN the NAS's hostname, and as names the hostname,
  `localhost`, `127.0.0.1` and every other IPv4 address `ifconfig` shows then. It never
  replaces an existing file, so to use another certificate, replace both files and restart. With
  only one of them, or when `openssl` fails, the start fails with an event, never on plain HTTP.
  The binary itself serves plain HTTP without `-tls-cert` and `-tls-key`, as tests and the dev
  server use it. Plain HTTP to the port gets versitygw's 400, which says to use `https://`.
- S3 is also served over plain HTTP on `:7074` (`-listen-http`, which the binary accepts only
  beside TLS). Why two: clients must connect by the NAS's IP with no setup, and no public CA
  certifies a private IP, so a client that cannot be given the certificate uses 7074. Requests are
  signed there too; object data is not encrypted. The AWS Go SDK refuses an unseekable upload body
  over plain HTTP, so a client that streams uploads uses 7070. The console's
  Overview shows both addresses, at the NAS's own IPv4 address whatever host the browser used,
  because a proxy in front of the console need not pass S3 on. The platform adapter takes the
  source address of the default route; without one, the console says the address was not found.
- How: `embedgw` gives every port in `Ports` its one certificate and runs once per process
  (`RunVersityGW`), so the plain port is a second `s3api` server, built with versitygw's own
  constructor and the options `RunVersityGW` builds from our config, on the same backend, IAM and
  metrics middleware. Each server sees whether its own connection is TLS, so SSE-C's TLS
  requirement and `aws:SecureTransport` stay right on both ports, which a proxy between them
  would break. A stop ends both servers at once, each with 10 s for its transfers, and the plain
  one has stopped before `RunVersityGW` closes the backend.
- Both servers keep connections alive (`KeepAlive`, `s3api.WithKeepAlive`). versitygw leaves it
  off by default, which answers every request with `Connection: close`, so each request paid a
  new TCP and TLS handshake.
- A client that connects directly trusts the certificate. The HTTPS address card on Overview
  downloads it as `nas-s3.pem` (`GET /open-s3-for-q/certificate`, for an administrator's session,
  with the file's CERTIFICATE blocks only, so a file that also holds the key does not give it
  away). Or copy it off the NAS as `admin` (uid 0; the state directory is root's alone, and the
  console's About page shows its path, for example `/share/<volume>_DATA/.open-s3-for-q`):
  `ssh admin@<nas> cat <state>/tls/cert.pem > nas-s3.pem`. Give that file to the client as
  its CA bundle, for example `AWS_CA_BUNDLE=nas-s3.pem` for the AWS CLI and SDKs, or
  `OS3Q_COMPAT_CA_FILE` for the compat tests. The certificate names only the addresses the NAS
  had when it was made; for a new one, remove both files, restart, and copy it again.

## 10. Repository layout

```
cmd/open-s3-for-q/     main: flags, config, wiring
internal/registry/     state file: spaces, buckets, keys
internal/gateway/      the file backend over the registry: bucket links, generated policies, startup recovery, abandoned uploads
internal/identity/     auth.IAMService implementation
internal/platform/     adapter interface, qnap and fake implementations
internal/admin/        API handlers, console pages, static files
internal/activity/     the console's activity log
internal/backup/       encrypted backup of the state
internal/metrics/      Prometheus metrics
internal/testport/     addresses for servers the tests start
internal/testcert/     certificate for a server a test starts
qpkg/                  qpkg.cfg, package_routines, service script, icons
scripts/               package build, third-party notices, release and repository settings
test/compat/           S3 client tests (R2, R3, per-client patterns)
test/qpkg/             service script test
docs/
```
