#!/bin/sh
# Print the QNAP App Center feed (repository.xml) for release VERSION, from qpkg/qpkg.cfg and the
# version's date in CHANGELOG.md.
# QNAP publishes no schema for this file: the elements follow QNAP's own feed (a NAS keeps a copy,
# /tmp/rssdoc/qpkgcenter_eng.xml) and those of myqnap.org and Emby. Run from the repository root:
#   scripts/repo-xml.sh 0.5.2 > repository.xml
set -eu

version=${1:?usage: $0 VERSION}
# A shell file, which the QDK sources too.
# shellcheck source=/dev/null
. qpkg/qpkg.cfg
repo=https://github.com/davidallada/open-s3-for-q
raw=https://raw.githubusercontent.com/davidallada/open-s3-for-q/main
date=$(sed -n "s/^## \[$version\] - //p" CHANGELOG.md | tr - /)
[ -n "$date" ] || { echo "CHANGELOG.md has no dated section for $version" >&2; exit 1; }

# internalName is QPKG_NAME: App Center pairs the feed entry with the installed app by it.
# Only an x86_64 package is built; TS-NASX86 is the x86_64 platform ID in both reference feeds.
# cachechk is when the feed was made. It does not make App Center read the feed sooner: on QuTS hero
# qpkgd, qpkg_cli and appRequest.cgi do not name it (2026-12-27), and wait an hour between reads.
# Without volumeSelect, App Center takes 0 and does not ask for the volume (its qpkg-core.js).
# snapshot fills the image area of the app's detail page; it and bannerImg follow pdulvp/qnap-store.
cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<plugins>
  <cachechk>$(date -u +%Y%m%d%H%M%S)</cachechk>
  <item>
    <name>$QPKG_DISPLAY_NAME</name>
    <internalName>$QPKG_NAME</internalName>
    <changeLog>$repo/releases</changeLog>
    <category>$QPKG_DISPLAY_NAME</category>
    <type>Utilities</type>
    <icon80>$raw/qpkg/icons/${QPKG_NAME}_80.png</icon80>
    <icon100>$raw/qpkg/icons/${QPKG_NAME}_100.png</icon100>
    <description><![CDATA[$QPKG_SUMMARY. Serve the files in your shared folders over the S3 API: objects are plain files, so the same data stays reachable over SMB and NFS. Access keys belong to NAS users, and an admin console on the NAS desktop manages spaces, buckets and keys, with ready-made settings for the AWS CLI, rclone and mc. Tested with container registries, PostgreSQL backups, ClickHouse, Kubernetes backups and etcd snapshots. The package is not signed: first turn on "Allow installation and execution of applications without a digital signature" in App Center Settings.]]></description>
    <fwVersion>$QTS_MINI_VERSION</fwVersion>
    <version>$version</version>
    <publishedDate>$date</publishedDate>
    <volumeSelect>$QPKG_VOLUME_SELECT</volumeSelect>
    <platform>
      <platformID>TS-NASX86</platformID>
      <location>$repo/releases/download/v$version/${QPKG_NAME}_${version}_x86_64.qpkg</location>
    </platform>
    <maintainer>$QPKG_AUTHOR</maintainer>
    <developer>$QPKG_AUTHOR</developer>
    <developerLink>$repo</developerLink>
    <forumLink>$repo/issues</forumLink>
    <tutorialLink>$repo#readme</tutorialLink>
    <language>English</language>
    <snapshot>$raw/docs/images/app-center-console.png</snapshot>
    <bannerImg>$raw/docs/images/readme-banner.jpg</bannerImg>
  </item>
</plugins>
EOF
