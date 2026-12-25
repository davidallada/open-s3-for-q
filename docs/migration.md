# Move clients from another S3 store

For the NAS administrator. How to move clients from another S3 store to Open S3 for Q, one client at
a time, and how to go back.

The commands in the `sh` blocks were run on 2026-12-25 on a Linux computer, not on a NAS, in the
order of this doc: with rclone v1.76.1, AWS CLI 2.44.8 and jq 1.8.2, from MinIO
RELEASE.2025-09-07T16-13-09Z to this server built from source. The data was 2,509 objects, 300 MiB,
one of them a 300 MiB multipart upload. What was not run is marked **not run**: above all the steps
in the console, whose labels are read from its source, and every client but rclone and the AWS CLI.

The examples use `192.0.2.10` for the NAS, `192.0.2.20:9000` for the old store and `app1` for the
bucket of the client that moves.

## 1. The way it goes

1. Find out whether the client can move (section 2).
2. Make its bucket and keys on the NAS (section 3).
3. Copy the bucket while the client still works on the old store (section 5), and check the copy
   (section 6).
4. Stop the client, copy what changed, check that, and switch the client (section 7).
5. Watch it. The old store stays as it was, so going back is a switch, or a copy the other way
   (section 9).

Then take the next client. Clients that share a bucket move together.

## 2. Before: can this client move?

**The bucket's settings on the old store.** With the AWS CLI and a key of the old store (for a
certificate your computer does not trust, set `AWS_CA_BUNDLE` to a file with it):

```sh
for q in get-bucket-versioning get-object-lock-configuration get-bucket-lifecycle-configuration \
  get-bucket-policy get-bucket-cors get-bucket-encryption get-bucket-notification-configuration \
  get-bucket-website list-multipart-uploads; do
  echo "== $q"; aws --endpoint-url https://192.0.2.20:9000 s3api $q --bucket app1
done
```

An error that the configuration does not exist, or an answer with no entries, means the bucket does
not use it. What the others mean for the move:

| The old store has | Open S3 for Q | So |
|---|---|---|
| Versioning | No versions | Only the newest version of each object is copied. A client that reads old versions cannot move |
| Object lock, retention, legal hold | No lock | The object is copied, the lock is not: a key that writes can delete it. A client that must have the lock cannot move |
| Lifecycle rules | None. Only unfinished uploads are removed, 24 hours after their last part | The client must delete its old objects itself |
| Bucket policy, ACLs, public access, website | A key reads, or reads and writes, a whole bucket | Give each client its own key. Nothing is served without one, but a presigned URL works |
| CORS | None | A web page on another address cannot fetch objects with a script |
| Server-side encryption | None | The files are stored as they are read: not encrypted by S3 |
| Notifications | None | A client that waits for them cannot move |
| Uploads in progress | | They are not copied. The client must finish or repeat them |

The client itself must use path-style addressing (`https://<nas>:7070/app1/...`) and SigV4, and
must not make buckets of its own. The full list of what is out of scope is in
[requirements.md §5](requirements.md#5-not-in-scope-for-v1).

**Keys that cannot be files.** Every object becomes a file at its key's path, so these keys are
refused:

| Key | Example | Error |
|---|---|---|
| Below another object's key | `a/b` when `a` is an object | `ObjectParentIsFile`, or `ExistingObjectIsDirectory` when `a` comes second |
| Ends in `/` and has content | `folder/` with 1 byte (an empty one is fine) | `DirectoryObjectContainsData` |
| A part longer than 255 bytes between two `/` | | `KeyTooLongError` |
| Has `//`, a leading `/`, or a part that is `.` or `..` | `a//b` | HTTP 400 |
| Has a folder of the NAS or of the server | `@Recycle/x`, `@Recently-Snapshot/x`, `.sgwtmp/x` | `ReservedObjectKey` |

The first copy shows the refused keys as errors. To find the first kind beforehand (section 4 sets
up rclone; no output is good):

```sh
below='{ k[$0] } END { for (x in k) { p = x; while (sub("/[^/]*$", "", p)) if (p in k) { print x; break } } }'
rclone lsf -R --files-only old:app1 | awk "$below"
```

**From MinIO, look on its disk too.** The MinIO release above stores `a/b` beside `a` but leaves `a/b`
out of every listing, so no copy and no check sees it. On the MinIO host, in the folder of one
drive, this prints such objects (GNU `find`):

```sh
find app1 -name xl.meta -printf '%h\n' | awk "$below"
```

Keys that differ only in upper and lower case stayed two objects on Linux; on a share of the NAS this
is **not run**.

**Size.** `rclone size old:app1` gives the number of objects and bytes. The Spaces page shows how much
each share has free.

## 3. Make the space, bucket, user and keys

In the console (**not run**). Buckets are made here only, not over S3.

1. **Spaces**, **Register space**: pick the share and the client's NAS user.
2. **Buckets**, **Create bucket**: the same name as on the old store, so the client keeps it, and
   **A new folder, named after the bucket**. A name can have lower-case letters, digits, hyphens and
   single dots; for any other name the client's setting must change too.
3. **Users and keys**, **Create key** on the client's NAS user, twice, each with **Only in these
   buckets** and **Read and write** for this bucket: one key for the client, and one labelled
   `copy app1` for rclone. Files belong to the NAS user of the key that wrote them, so both keys are
   of the same user. With a key of its own for the copy, the client's can be turned off alone.

## 4. rclone, HTTPS and plain HTTP

Install [rclone](https://rclone.org/downloads/) on a computer with a fast link to both stores: all
data goes through it. `rclone config file` prints where its configuration is. Put both stores there:

```ini
[old]
type = s3
provider = Minio
endpoint = https://192.0.2.20:9000
region = us-east-1
access_key_id = <key of the old store>
secret_access_key = <its secret>

[nas]
type = s3
provider = Other
endpoint = https://192.0.2.10:7070
region = us-east-1
access_key_id = <the copy key>
secret_access_key = <its secret>
force_path_style = true
override.ca_cert = /path/to/nas-s3.pem
```

`provider` of `old` is your store's name in [rclone's list](https://rclone.org/s3/).

| | HTTPS, port 7070 | Plain HTTP, port 7074 |
|---|---|---|
| Use it | Where you can | For a client that cannot be given the certificate |
| On the network | Encrypted | Object data, metadata and access key IDs are readable. Requests are signed, so the secret is never sent |
| Certificate | Self-signed: download `nas-s3.pem` from the HTTPS address card on **Overview** | None |
| rclone | `override.ca_cert` as above | `endpoint = http://192.0.2.10:7074`, without `override.ca_cert` |
| Clients | The client's CA bundle setting, `AWS_CA_BUNDLE=nas-s3.pem` for the AWS CLI and SDKs | The `http://` address |

- Use `override.ca_cert`, not `--ca-cert nas-s3.pem`: the flag replaces the certificates your computer
  trusts, for both stores, and the old one then fails. An old store with a certificate of its own gets
  its own `override.ca_cert`. Only `rclone backend` commands ignore it and need the flag.
- The certificate is valid for the addresses the NAS had when it was made. To use your own, see
  [architecture.md §9](architecture.md#9-packaging-r12).

## 5. Copy

### Over S3

The client keeps working on the old store.

```sh
rclone copy --metadata --dry-run old:app1 nas:app1
rclone copy --metadata --progress old:app1 nas:app1
```

If it stops, run it again: it copies what is missing or has changed. It must end with exit code 0;
each key it could not copy is an `ERROR` line.

| | Kept |
|---|---|
| Bytes, key, `Content-Type` | Yes |
| User metadata, `Cache-Control`, `Content-Disposition`, `Content-Language` | Only with `--metadata`. It also adds `btime` |
| Time of the last change | In the user metadata `mtime`, which rclone reads. The object's `Last-Modified` is the time of the copy: a client that deletes by that date keeps the copied objects longer |
| ETag | No. Here it is a checksum such as `"CRC64NVME-yvrynADew4o="`, not an MD5 |
| Tags, old versions, locks, uploads in progress | No |

Do not add `--checksum`. The stores have no common checksum, so rclone then compares sizes only, and it
missed an object that had changed and kept its size.

### Files that are on the NAS already

Files in a folder are objects as soon as the folder is a bucket: nothing is imported (R1). In step 2 of
section 3 pick that folder instead of a new one. Files that are elsewhere can be copied into the
folder over SMB or NFS, or with rsync.

- **It works only for plain files.** MinIO's own data folder is not: there `report.txt` is a folder
  with a file `xl.meta`. Copy such a store over S3. The console refuses a share that the NAS
  vendor's own S3 app serves; copy that over S3 too, into another share.
- `Last-Modified` is the file's own time. There is no user metadata, the ETag is empty, and
  **every file is served as `text/plain; charset=utf-8`**.
- Hidden files such as `.DS_Store` are objects too.

If the client needs the right type, set it per file ending. This rewrites larger files (a 30 MB one
here), so their time becomes now. A file that is replaced later, as rsync does, is `text/plain` again:

```sh
aws --endpoint-url https://192.0.2.10:7070 s3 cp s3://photos/ s3://photos/ --recursive \
  --exclude '*' --include '*.jpg' --content-type image/jpeg --metadata-directive REPLACE
```

Check it against the folder the files came from: `rclone check --download /path/to/files nas:photos`.

**Never run `rclone sync` to a folder that already had files:** it deletes every file the old store
does not have.

## 6. Check the copy

```sh
rclone check --download old:app1 nas:app1
```

It reads every object from both stores and compares the bytes. `0 differences found` and exit code 0
are good. While the client still works, an object it has just changed is a difference; the last copy
brings it.

**Without `--download` the check proves little.** ETags here are not MD5, so rclone compares only names
and sizes and says `hashes could not be checked`. With one byte of a copied file changed on disk,
`rclone check` still said `0 differences found`; `rclone check --download` said `contents differ`. A
second `rclone copy` does not repair such an object: delete it with `rclone deletefile` and copy again.

Compare the metadata too (bash and jq; it leaves out the times, which differ):

```sh
meta() { rclone lsjson -R --files-only --metadata "$1" |
  jq -c '.[] | [.Path, .Size, (.Metadata | del(.btime, .mtime, .tier))]' | sort; }
diff <(meta old:app1) <(meta nas:app1) && echo same
```

## 7. Switch one client

Before you begin, run the last copy with `--dry-run` to see how long it takes. It asks each store
about every object once (5,018 requests for 2,509 objects), changed or not.

1. **Stop the client's writes.** Stop the client, or its schedule. Let uploads finish.
2. **Copy what changed.** `sync` also deletes from the NAS what the client has deleted since. Read the
   dry run first:

   ```sh
   rclone sync --metadata --dry-run old:app1 nas:app1
   rclone sync --metadata --combined last.txt old:app1 nas:app1
   rclone sync --metadata -v old:app1 nas:app1
   ```

   The third must say `There was nothing to transfer`. Otherwise something still writes to the old
   store. After an error `sync` deletes nothing; fix it and run it again.
3. **Check.** With section 6 done, only what the last copy brought needs its bytes compared; the
   second check is names and sizes of everything:

   ```sh
   grep '^[+*]' last.txt | cut -c3- > changed.txt
   rclone check --download --files-from-raw changed.txt old:app1 nas:app1
   rclone check old:app1 nas:app1
   ```

4. **Close the old store to the client:** turn its key there off, or make it read only (**not run**).
   A client you forgot then fails instead of writing where nobody looks.
5. **Switch the client:** the address, the new access key and secret, region `us-east-1`, path-style
   addressing, and the certificate (section 4). Start it.
6. **Watch.** Let it write one object and read an old one. **Last used** of its key on **Users and
   keys** shows that it reached the NAS (**not run**).

**From now on never run section 5 or step 2 again for this client.** `sync` from the old store would
delete what the client has written to the NAS.

Keep the old store until the client has done everything it does, a restore included.

## 8. What is special per client

What each client sends is in [requirements.md §2](requirements.md#2-clients). None of these clients was
moved in the rehearsal, except rclone.

| Client | When you move it |
|---|---|
| Container registry | Blobs are up to several GB, so make the first copy days ahead. Stop pushes: an upload in progress is not copied, and is pushed again |
| PostgreSQL backup tool | `wals/` can pass 100,000 objects, so time the dry run. PostgreSQL keeps its WAL while the tool is stopped and needs the disk space for it (**inferred**). Copy `base/` and `wals/` together: retention and restore list both |
| Kubernetes backup operator | It asks for the bucket each time it connects, so the bucket and key must be there first. Retention lists the bucket's root, and removes the old backups only if they were copied |
| etcd snapshots | Snapshots carry user metadata: copy with `--metadata`. An upload must finish within the client's timeout, 5 minutes by default: time one after the switch |
| Web app with presigned URLs | A URL signed before the switch works only on the old store (run: on the NAS it got 403), so keep that store until the last one has expired. Browsers open the new URLs, and do not trust the self-signed certificate (**inferred**): use your own. Types matter here; section 5 says what keeps them |
| ClickHouse S3 disks | It never lists the bucket, so it notices a missing object only when it reads it: do not skip section 6. Stop the server for the last copy, as merges write too (**inferred**) |
| rclone | It goes on where it was: after the move, `rclone copy` of the same files copied nothing (run). Its scripts must not use `--checksum` (section 5) |

## 9. Go back

**The client has written nothing to the NAS.** Turn its old key on again and point it back at the old
store. To be sure, this must say `There was nothing to transfer`:

```sh
rclone sync --metadata --dry-run -v nas:app1 old:app1
```

**The client has written to the NAS,** and you want to keep that:

1. Stop the client. In the console, **Turn off** its key, and set **Access** of the copy key to **Read
   only**, so nothing changes the NAS any more (**not run** in the console; run with the same settings
   in the state file: the client then gets `InvalidAccessKeyId`, and a write with the copy key
   `AccessDenied`).
2. Copy back. The old store's key must be able to write again. Read the dry run first: it lists what
   will be overwritten and deleted on the old store.

   ```sh
   rclone sync --metadata --dry-run nas:app1 old:app1
   rclone sync --metadata nas:app1 old:app1
   rclone check --download nas:app1 old:app1
   ```

   Only what the client changed is copied. A bucket with versioning keeps the versions from before.
   A bucket with object lock was not tried.
3. Turn the client's old key on again, point it back at the old store, and start it.

To drop what it wrote to the NAS instead, do steps 1 and 3 only.

To try again later, turn the key on, give the copy key **Read and write**, and start at section 7.
Removing the bucket in the console leaves its folder and files in the share.

## 10. Troubleshooting

| You see | Why | Do |
|---|---|---|
| `certificate signed by unknown authority` | The certificate is not given, or `--ca-cert` replaced the others | Section 4 |
| `InvalidAccessKeyId` | The key is off, revoked, or of the other store | Check the key on **Users and keys** |
| `SignatureDoesNotMatch` | Wrong secret | **Show secret** on the key |
| `AccessDenied` on a copy | No bucket of that name (rclone then tries to make it), or the key may not write there | Compare the name; check **Access** of the key |
| `This listener serves TLS; retry with https://` | `http://` to port 7070 | `https://`, or port 7074 |
| `not deleting files as there were IO errors` | Some object was refused or failed | Find its `ERROR` line; section 2 lists refused keys |
