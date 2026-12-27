#!/bin/sh
# Make the edits of a release PR, from the repository root:
#   scripts/prepare-release.sh [VERSION]
# VERSION is X.Y.Z, with or without a leading v.
# Without VERSION, the patch number of QPKG_VER goes up by one. It sets QPKG_VER in
# qpkg/qpkg.cfg, turns CHANGELOG.md's [Unreleased] section into the new version's, dated today
# (UTC), and regenerates repository.xml from both. It prints the version.
set -eu

current=$(sed -n 's/^QPKG_VER="\(.*\)"$/\1/p' qpkg/qpkg.cfg)
version=${1:-}
version=${version#v}  # v1.2.3 is taken as 1.2.3
if [ -z "$version" ]; then
    version=$(echo "$current" | awk -F. '{ printf "%d.%d.%d", $1, $2, $3 + 1 }')
fi
echo "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || { echo "version $version is not X.Y.Z" >&2; exit 2; }
[ "$version" != "$current" ] || { echo "QPKG_VER is already $version" >&2; exit 2; }
grep -q "^## \[$version\]" CHANGELOG.md && { echo "CHANGELOG.md already has $version" >&2; exit 2; }
grep -q '^## \[Unreleased\]$' CHANGELOG.md || { echo "CHANGELOG.md has no '## [Unreleased]' line" >&2; exit 2; }

sed -i "s/^QPKG_VER=\".*\"$/QPKG_VER=\"$version\"/" qpkg/qpkg.cfg
sed -i "s/^## \[Unreleased\]$/## [Unreleased]\n\n## [$version] - $(date -u +%Y-%m-%d)/" CHANGELOG.md
scripts/repo-xml.sh "$version" > repository.xml
echo "$version"
