# open-s3-for-q

## Install from QNAP App Center

This repository is a third-party App Center repository: App Center installs the app
from it and offers each new release as an update.

1. In App Center, open **Settings**. On **General**, turn on **Allow installation and
   execution of applications without a digital signature**: the package is not signed by QNAP.
2. On **App Repository**, click **Add** and enter:
   - Name: `Open S3 for Q`
   - URL: `https://raw.githubusercontent.com/davidallada/open-s3-for-q/main/repository.xml`
3. Install **Open S3 for Q** from the new repository.

The feed lists the x86_64 package only.

## Releasing

After the release workflow publishes a tag `vX.Y.Z`, the `repo-feed` workflow runs
`scripts/repo-xml.sh X.Y.Z > repository.xml` and commits it, so App Center sees the
release. The feed takes its name, summary and minimum QTS version from `qpkg/qpkg.cfg`;
to regenerate it by hand, run the same command and commit.
