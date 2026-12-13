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
    <description>$(cfg QPKG_SUMMARY)</description>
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
  </item>
</plugins>
EOF
