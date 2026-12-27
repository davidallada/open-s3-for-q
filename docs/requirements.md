# Requirements

What Open S3 for Q must do, ranked, with the client that needs each item. A feature with no client is
in §5, not in scope.

Labels: **verified** = tested against Open S3 for Q with that client (measured before public
release); **inferred** = expected from how that client normally behaves.

## 1. Context

Open S3 for Q targets QuTS hero h6.0 on x86_64 (tested on h6.0.2; see [nas-platform.md](nas-platform.md)).
It keeps two properties: objects are plain files in NAS shares, and S3 identities are NAS users.
The design decisions are in [architecture.md](architecture.md#decisions).

## 2. Clients

The kinds of S3 client Open S3 for Q is built for, and what each needs from S3. Every row is
verified: each client was tested against Open S3 for Q (measured before public release).

| Client | What it needs from S3 |
|---|---|
| A container registry (e.g. zot) | Path-style, region `us-east-1`, SigV4. Objects up to several GB. Multipart upload in 10 MiB parts, then a move: `CopyObject` for a blob up to 5 GiB, **UploadPartCopy in 32 MiB parts** above (the threshold is zot's `multipartcopythresholdsize` setting). HEAD/GET-heavy; every blob read is a range GET. No `CreateBucket`. |
| A PostgreSQL backup tool (Barman, as used by CloudNativePG) | Path-style, region `us-east-1`, SigV4 (boto3). A base backup is a multipart upload in parts of about 20.5 MiB; each WAL is one `PutObject`. Delimited ListObjectsV2 of `base/` and `wals/`, and one flat listing of a server's whole `wals/` per retention run, which can pass 100,000 keys. Retention lists each WAL folder it deletes whole with **ListObjects v1**, and deletes with `DeleteObjects` of up to 1,000 keys. No `CreateBucket`. Checksums: with `when_required`, uploads carry none (`DeleteObjects` still sends `x-amz-checksum-crc32`); the SDK's defaults (`aws-chunked` with a CRC32 trailer) also work. |
| A Kubernetes backup operator (minio-go) | Path style, region set, so no `GetBucketLocation`. A `HeadBucket` each time it makes its client. A backup is one `PutObject` with `UNSIGNED-PAYLOAD` and no checksum header. A restore is `ListObjectsV2` and `GetObject`. Retention lists the bucket root with `ListObjectsV2` and deletes with single `DeleteObject`s. No `CreateBucket` or copy calls. |
| etcd snapshots of a Kubernetes distribution (minio-go) | A `HeadBucket` when it makes its client. A snapshot is a multipart upload in 16 MiB parts, `UNSIGNED-PAYLOAD`, no checksum header, user metadata `x-amz-meta-*` on `CreateMultipartUpload`. It lists with `ListObjectsV2` and `HeadObject`, prunes with `DeleteObject`, and a restore reads with `GetObject`. The upload must finish within the client's timeout, 5 minutes by default. No `CreateBucket` or copy calls. |
| A web app that keeps media behind presigned URLs (aws-sdk-js v3, checksums `WHEN_REQUIRED`) | Path style. Its own `PutObject`s sign the payload and carry no checksum header; it reads with `ListObjectsV2` and `GetObject`. Media goes through a **presigned PUT** that signs `x-amz-checksum-sha256`, which the server must check, and a **presigned GET**. Deletes are `DeleteObjects` with `x-amz-checksum-crc32`. No `CreateBucket`, `HeadBucket` or copy calls. Batch export (multipart, presigned GET) is not tested. |
| A log store using S3 disks (ClickHouse) | Path style, SigV4 with `UNSIGNED-PAYLOAD`. A file up to 32 MiB is one `PutObject`. A larger one is a multipart upload: a 32 MiB first part, then 16 MiB parts; a backup is one such `.tar`. Reads are range GETs, and a backup's restore reads with no range. Deletes are `DeleteObjects`; a single `DeleteObject` is sent only in the start-up access check and once per backup. `Content-MD5` is sent on `PutObject`, `UploadPart` and `DeleteObjects`, with no flexible checksums (`x-amz-checksum-*`). No `CreateBucket`, `HeadBucket`, listing or copy calls. |
| rclone (provider `Other`, `rclone copy`) | Lists with **ListObjects v1** and `HEAD`s each object it might skip. Each file below rclone's 200 MiB multipart cutoff is one `PutObject` with `Content-MD5`, `UNSIGNED-PAYLOAD` and `x-amz-meta-mtime`. No `CreateBucket`, `HeadBucket` or copy calls. |

## 3. Must have (v1)

| ID | Requirement | Needed by |
|---|---|---|
| R1 | Every object is a plain file at `<share>/<bucket dir>/<key>`, readable and writable over SMB/NFS. Files already in a registered folder appear as objects with no import. | All; [decision 1](architecture.md#decisions) |
| R2 | Multipart upload is correct for any part sizes and any arrival order, including UploadPartCopy with a source range. A regression test uploads non-uniform parts, re-uploads a part and copies in 32 MiB ranges, then compares bytes. | Container registry |
| R3 | `Content-MD5` and `x-amz-checksum-*` (CRC32, CRC32C, CRC64NVME, SHA1, SHA256) are verified on every write, including `aws-chunked` bodies with trailers. Current AWS SDKs work with default settings. | PostgreSQL backup (boto3), any current AWS SDK client |
| R4 | SigV4 header and presigned-URL auth, path-style addressing, any region string accepted. | All |
| R5 | Core object API: Put, Get (with Range), Head, Delete, DeleteObjects, CopyObject, ListObjectsV2 and V1 with prefix, delimiter and paging, ListBuckets, HeadBucket, user metadata, Content-Type. | All |
| R6 | An S3 identity is a NAS user (local, and domain users if `getent passwd` resolves them). Each user can have several access keys. A key stops working when its NAS user is deleted or disabled. | [Decision 2](architecture.md#decisions) |
| R7 | A NAS user can use a storage space only when on that space's access list, and then has full access to its buckets. Each key has read and write, or read only, in every bucket of its user's spaces, or its own level in each bucket it names, or no bucket; any other bucket refuses it. Read only lists and reads; read and write also writes, overwrites and deletes. Files the user creates are owned by that user's uid. | [Decision 4](architecture.md#decisions); least privilege for clients that share a NAS user and a space (e.g. a backup tool's key should not reach the container registry's bucket) |
| R8 | A storage space is an existing share. A bucket is a folder in a registered space. Buckets on different pools (SSD and HDD) are served by one endpoint. | Container registry (SSD), PostgreSQL backup (HDD); [decision 5](architecture.md#decisions) |
| R9 | Secrets are never logged and never in a file a non-root user can read. A NAS administrator sees a key's secret at its creation, and again on request in the console (Show secret, a POST), with every request recorded in Activity. | Security; administrators who lose a key's secret |
| R10 | Work in progress is invisible: temp files and multipart staging never appear as objects, and a failed write leaves no partial file at the key's path. | All; SMB users |
| R11 | An admin web UI and API to manage spaces, buckets, users and keys, open only to NAS administrators. | NAS administrators |
| R12 | Installs, upgrades and uninstalls as a QPKG on QuTS hero h6.0. Uninstall never deletes object data. One process, one static binary. | NAS administrators |
| R13 | A crash or `kill -9` at any point never leaves a completed object lost or silently corrupt. Tested with `kill -9` during writes (measured before public release); a power loss is not tested. | Container registry; upstream versitygw issue #2542 |
| R14 | Liveness and readiness endpoints; one log file on the NAS, moved aside at start once it is over 10 MiB. | Operations |
| R15 | Migration path from an existing S3 store with a per-client cutover and a rollback: [migration.md](migration.md). | All |

## 4. Should have (after v1 works for the container registry)

| ID | Requirement | Needed by |
|---|---|---|
| S1 | Prometheus `/metrics`: request rate, latency and errors per operation, bytes in and out. Built, off unless `-metrics-listen` is set (the package sets `:7072`). Counts, latency, errors and bytes are per HTTP method and resource kind (service, bucket, object), not per S3 action; why, and what per action needs, is in [architecture.md §8](architecture.md#8-observability-r14-s1). | Monitoring (Prometheus) |
| S2 | Abandoned multipart uploads are aborted after a configurable age. Built: `-abort-uploads-after`, 24 h by default, measured from the upload's last part ([architecture.md §2](architecture.md#2-s3-layer)). | Clients that abandon uploads, e.g. the container registry |
| S3 | TLS on the S3 listener: in the package HTTPS on 7070, and plain HTTP on 7074 beside it. The certificate is self-signed and made at the first start, unless the administrator supplies both files ([architecture.md §9](architecture.md#9-packaging-r12)). Hard requirement: a client can connect by the NAS's local IP (e.g. 192.0.2.10) with no setup; no public CA certifies a private IP, so that is the plain port. Requests are signed on both; on 7074 object data crosses the LAN unencrypted. | Clients that reach the NAS directly, and reverse proxies that forward over HTTPS without verifying |
| S4 | Usage per space and per bucket in the UI, from the dataset's ZFS accounting, not a tree walk. Per space is built: one `statfs` of the space's share, which on the NAS is a ZFS dataset of its own and reports that dataset alone ([nas-platform.md](nas-platform.md)). Per bucket stays open. | NAS administrators |
| S5 | Events to the QTS notification center: key created or deleted, bucket registered or removed. | NAS administrators |
| S6 | Presigned POST. | No client today. |
| S7 | An encrypted backup of the state directory, which holds every key, to a folder on a share, from where it is copied off the NAS. Set up, changed and turned off in the console; off until then. Built: encrypted with age and a password the administrator keeps off the NAS, at start, after every change and daily, the newest 1 to 365 kept and the last of each day for as many days ([backup-and-restore.md](backup-and-restore.md)). | NAS administrators, to rebuild the keys and settings after the state is lost |

## 5. Not in scope for v1

Each needs a client before it moves up.

| Item | Why not now |
|---|---|
| Kernel-enforced per-user file access (S3 obeys folder ACLs) | No client needs it; [decision 4](architecture.md#decisions). |
| Creating shares or ZFS datasets, quota and WORM from our app | Not supported by the platform's documented interfaces; [decision 5](architecture.md#decisions). |
| A listing index | Measure the directory walk on real data first. |
| Versioning, object lock, lifecycle expiry | No client uses them. |
| Virtual-host-style addressing, CORS, public buckets, website hosting | No client uses them. |
| Real MD5 ETags for files written over SMB | No client reads such files over S3 yet. |
| Server-side encryption | No client uses it. |
| SigV2 | All clients use SigV4. |
| STS, IAM identity policies, versitygw's IAM API service | No client; they also change ListBuckets and CreateBucket ([architecture §4](architecture.md#access-model-rationale)). |
| S3 users that are not NAS users | No client needs one. The way to add them is in [architecture §4](architecture.md#access-model-rationale). |
| Groups, prefix grants, admin-written policy statements | No client. Prefix grants need a test with the clients first. |
| Swift API | Nothing depends on it. |

## 6. Constraints

- **Go, one static binary** (`CGO_ENABLED=0`): the NAS's C library is old, and the S3 layer is
  versitygw ([decision 3](architecture.md#decisions)).
- **Multipart staging sits on the same dataset as the bucket.** The final step is then a rename or
  link, and QNAP's ZFS clones the parts into the object instead of copying them (verified through
  versitygw; see [nas-platform.md](nas-platform.md)), within one dataset, never across pools, and
  only at offsets that are multiples of 128K.
- **Unsigned QPKG**: App Center must allow unsigned apps, and a firmware update can reset that.
- **Nothing in the root file system survives a reboot** on QTS: state lives on the install volume,
  beside the QPKG directory ([architecture.md §9](architecture.md#9-packaging-r12)).
