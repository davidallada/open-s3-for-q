# Security

## Supported versions

Only the latest release gets security fixes. Before 1.0, a fix ships in a new release, not as a
patch to an older one.

## Report a vulnerability

Report it privately, through GitHub's private vulnerability reporting:
[Report a vulnerability](https://github.com/davidallada/open-s3-for-q/security/advisories/new).
Do not open a public issue for it.

Include:

- the version (the console's About page shows it) and the QuTS hero firmware version;
- what an attacker needs: network access to which port, an S3 key, a NAS account, a NAS
  administrator's session;
- the steps to reproduce it, and what happens against what should happen;
- whether it is already public, and your name for the credit if you want one.

You get an answer when the report has been read, and again when a fix is released.

## What the server trusts

These are by design. A report that one of them does not hold is a vulnerability.

- **It runs as root on the NAS.** It must, to give each new file to the NAS user whose key wrote
  it, and to ask the NAS whether a browser session is an administrator's. A flaw in it is a flaw
  with root's rights.
- **The console answers only a NAS administrator.** It has no login of its own. It listens on
  `127.0.0.1:7071` only (the binary refuses an address that is not loopback), and the NAS's web server passes
  `/open-s3-for-q` on to it. Every request asks the NAS whether its session cookie belongs to a
  logged-in administrator; requests from another site are refused. Without such a session a page
  shows no data and every change is refused. `/healthz`, `/readyz` (which bucket is not served,
  and why) and the static files need no session.
- **S3 requests are signed with the key's secret (AWS Signature Version 4).** Each key belongs to a
  NAS user and reaches only the buckets of the spaces that list that user, and of those only the
  ones it is given, at its level there: read only, or read and write. A key whose user no
  longer exists is refused. versitygw's own admin API is not served on the S3 ports; it listens
  only on a loopback port the kernel picks, and nothing uses it.
- **Secret keys are stored in clear** in the state directory, in files only root can read. Signature
  checks need the raw secret, so it cannot be hashed. Anyone with root on the NAS can read them.
- **Port 7074 is plain HTTP.** Requests there are signed, so the secret key is not sent, but nothing
  is encrypted: anyone on the network path can read object data, metadata and access key IDs, and
  could replay a captured request while its signature is valid. Use 7070 (HTTPS) wherever the
  client can be given the certificate.
- **The HTTPS certificate on 7070 is self-signed** unless you replace it. A client that skips
  certificate checks instead of trusting that certificate can be intercepted.
- **Metrics on 7072 are plain HTTP with no login.** They count requests by method and kind; no
  label names a bucket, object or key.
- **Backups of the state are encrypted** with [age](https://age-encryption.org) and the password
  the administrator sets. The files are readable by all on their share; their safety rests on the
  password.
