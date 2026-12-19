#!/bin/sh
# Print the QNAP App Center feed (repository.xml) for release VERSION, from qpkg/qpkg.cfg.
# QNAP publishes no schema for this file: the elements follow the working feeds of
# myqnap.org and Emby. Run from the repository root:
#   scripts/repo-xml.sh 0.5.2 > repository.xml
set -eu

version=${1:?usage: $0 VERSION}
cfg() { sed -n "s/^$1=\"\(.*\)\"$/\1/p" qpkg/qpkg.cfg; }
name=$(cfg QPKG_NAME)
author=$(cfg QPKG_AUTHOR)
repo=https://github.com/davidallada/open-s3-for-q
raw=https://raw.githubusercontent.com/davidallada/open-s3-for-q/main

# internalName is QPKG_NAME: App Center pairs the feed entry with the installed app by it.
# Only an x86_64 package is built; TS-NASX86 is the x86_64 platform ID in both reference feeds.
# cachechk is the timestamp App Center compares to decide whether to re-read the feed.
# snapshot fills the image area of the app's detail page; it and bannerImg follow pdulvp/qnap-store.
cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<plugins>
  <cachechk>$(date -u +%Y%m%d%H%M%S)</cachechk>
  <item>
    <name>$(cfg QPKG_DISPLAY_NAME)</name>
    <internalName>$name</internalName>
    <changeLog>$repo/releases</changeLog>
    <category>$(cfg QPKG_DISPLAY_NAME)</category>
    <type>Utilities</type>
    <icon80>$raw/qpkg/icons/${name}_80.png</icon80>
    <icon100>$raw/qpkg/icons/${name}_100.png</icon100>
    <description><![CDATA[$(cfg QPKG_SUMMARY). Serve the files in your shared folders over the S3 API: objects are plain files, so the same data stays reachable over SMB and NFS. Access keys belong to NAS users, and an admin console on the NAS desktop manages spaces, buckets and keys, with ready-made settings for the AWS CLI, rclone and mc. Tested with container registries, PostgreSQL backups, ClickHouse, Kubernetes backups and etcd snapshots. The package is not signed: first turn on "Allow installation and execution of applications without a digital signature" in App Center Settings.]]></description>
    <fwVersion>$(cfg QTS_MINI_VERSION)</fwVersion>
    <version>$version</version>
    <platform>
      <platformID>TS-NASX86</platformID>
      <location>$repo/releases/download/v$version/${name}_${version}_x86_64.qpkg</location>
    </platform>
    <maintainer>$author</maintainer>
    <developer>$author</developer>
    <developerLink>$repo</developerLink>
    <forumLink>$repo/issues</forumLink>
    <tutorialLink>$repo#readme</tutorialLink>
    <language>English</language>
    <snapshot>$raw/docs/images/app-center-console.png</snapshot>
    <bannerImg>$raw/docs/images/readme-banner.jpg</bannerImg>
  </item>
</plugins>
EOF
