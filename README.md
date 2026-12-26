![Open S3 for Q: an S3 API for the data on a QNAP NAS](docs/images/readme-banner.jpg)

# Open S3 for Q

[![CI](https://github.com/davidallada/open-s3-for-q/actions/workflows/ci.yml/badge.svg)](https://github.com/davidallada/open-s3-for-q/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](https://github.com/davidallada/open-s3-for-q/blob/main/LICENSE)

An S3-compatible object server for a QNAP NAS with QuTS hero, packaged as a QPKG. Objects are
plain files in NAS shared folders, so the same data is reachable over S3, SMB and NFS. S3 access
keys belong to NAS users. The S3 protocol layer is [versitygw](https://github.com/versity/versitygw),
embedded in one static Go binary.

It is tested with a container registry, a PostgreSQL backup tool, ClickHouse S3 disks, a
Kubernetes backup operator, etcd snapshots, a web app that serves media through presigned URLs,
and rclone. [Requirements](docs/requirements.md#2-clients) lists what each one needs from S3.

Status: pre-1.0. It targets QuTS hero h6.0 on x86_64 and is tested on h6.0.2. Out of scope for
v1: object versioning, object lock, lifecycle rules, public buckets, and virtual-host-style
addressing.

## Install

The package is not signed. First, in App Center, open **Settings** and on **General** turn on
**Allow installation and execution of applications without a digital signature**. Then install
it one of two ways.

**From App Center, with updates:** on **App Repository**, click **Add**, name it
`Open S3 for Q` and enter the URL
`https://raw.githubusercontent.com/davidallada/open-s3-for-q/main/repository.xml`. Install
**Open S3 for Q** from it, and App Center offers each new release as an update.

**By hand:** download the `.qpkg` from the latest
[release](https://github.com/davidallada/open-s3-for-q/releases), check it against the release's
`SHA256SUMS`, and install it with **Install Manually** in App Center.

New releases also have a signed attestation that this repository's release workflow built the
package, and from which commit. App Center does not check it. The
[GitHub CLI](https://cli.github.com/), logged in to GitHub, does:

```sh
gh attestation verify open-s3-for-q_<version>_x86_64.qpkg --repo davidallada/open-s3-for-q \
  --signer-workflow davidallada/open-s3-for-q/.github/workflows/release.yml
```

It also fails for a package that has no attestation, such as 0.5.5 and older.

Either way, pick the volume for the app's state (keys, settings and the TLS certificate).

A firmware update can turn the App Center setting off again. If the app does not start after one,
turn it back on.

Uninstall keeps the state (keys and settings) and never touches a share. Its event in the NAS log
says where the state is and how to delete it.

## First steps

1. Open **Open S3 for Q** from the NAS desktop, or `/open-s3-for-q/` on the NAS's web address,
   logged in as an administrator. The console has no login of its own: it answers only a browser
   with an administrator's NAS session.
2. **Spaces**: register a shared folder as a space, and list the NAS users who may use it.
3. **Buckets**: register a folder in the space as a bucket, or make a new folder for it.
4. **Users and keys**: create an access key for a user on the space's list. It can read and
   write in every bucket of the user's spaces, or you choose the buckets and, for each, read only
   or read and write. The panel shows the secret and ready-made settings for the AWS CLI, rclone,
   mc and environment variables.
5. Point the client at the NAS, with path-style addressing and region `us-east-1`. With the AWS
   CLI, after `aws configure` with the key, as the panel shows:

   ```sh
   aws configure set default.s3.addressing_style path
   aws --endpoint-url https://<nas>:7070 --ca-bundle nas-s3.pem s3 cp report.pdf s3://<bucket>/
   ```

   `nas-s3.pem` is the NAS's certificate (see [Ports](#ports)).

Buckets are made and removed in the console (or its admin API) only. S3 `CreateBucket` for a bucket the key may
already use answers `BucketAlreadyOwnedByYou`; any other `CreateBucket` or `DeleteBucket` is
refused.

## Ports

| Port | What | Reached |
|---|---|---|
| 7070 | S3 over HTTPS | from the network; a self-signed certificate is made at the first start |
| 7074 | S3 over plain HTTP | from the network, for clients that connect by IP and cannot be given the certificate |
| 7071 | console and admin API | on `127.0.0.1` only; the NAS's web server passes `/open-s3-for-q` on to it |
| 7072 | Prometheus metrics, `GET /metrics` | from the network, no login; it holds no secret |

Requests on 7074 are signed, so the secret key is never sent, but nothing is encrypted: object
data, metadata and access key IDs cross the network in clear. Use 7070 where you can. To trust the
certificate, download it from the HTTPS address card on the console's Overview, or copy
`<state>/tls/cert.pem` off the NAS (the console's About page shows the state path), and give it to
the client as its CA bundle, for example `AWS_CA_BUNDLE=nas-s3.pem`. To use
your own certificate, replace `cert.pem` and `key.pem` and restart the app. Details:
[Architecture, packaging](docs/architecture.md#9-packaging-r12).

## Build from source

Go, at the version in `go.mod`:

```sh
CGO_ENABLED=0 go build ./cmd/open-s3-for-q
```

`scripts/build-qpkg.sh` builds the `.qpkg` with QNAP's QDK. [AGENTS.md](AGENTS.md) has the tests,
the checks CI runs, and how to run the server and the console off the NAS.

## Docs

- [Requirements](docs/requirements.md): what it must do, and what is out of scope
- [Architecture](docs/architecture.md): components, identity and access, state, packaging
- [NAS platform](docs/nas-platform.md): firmware, ZFS, file cloning, tools on the NAS
- [Console design](docs/console-design.md): the admin console's components and words
- [Backup and restore](docs/backup-and-restore.md): back up the app's state and restore it
- [Move clients from another S3 store](docs/migration.md): one client at a time, with a way back

Contributing: [CONTRIBUTING.md](CONTRIBUTING.md). Security reports: [SECURITY.md](SECURITY.md).
Changes: [CHANGELOG.md](CHANGELOG.md).

## License

[Apache-2.0](LICENSE). Built on [versitygw](https://github.com/versity/versitygw) (Apache-2.0).
Each release package also holds `THIRD_PARTY_NOTICES`, the licenses and notices of the Go modules,
fonts and icons built into it.

---

QNAP and QuObjects are trademarks of QNAP Systems, Inc. This project is an independent open-source
alternative and is not affiliated with, endorsed by, or sponsored by QNAP Systems, Inc.
