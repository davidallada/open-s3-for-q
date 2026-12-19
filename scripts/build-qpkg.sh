#!/bin/sh
# Builds out/open-s3-for-q_<version>_x86_64.qpkg from this checkout: the static
# binary into the package tree, then QNAP's QDK. Used by CI and by the release
# workflow, on an Ubuntu runner; it installs the QDK with apt when qbuild is missing.
set -eu
cd "$(dirname "$0")/.."

CGO_ENABLED=0 go build -trimpath -o qpkg/x86_64/open-s3-for-q ./cmd/open-s3-for-q
# The QDK installs shared/ into the app's folder beside the binary. The notices are made from the
# same build list as the binary (CGO_ENABLED=0 here too), and fail the build when a module has no license.
CGO_ENABLED=0 go run ./scripts/third-party-notices ./cmd/open-s3-for-q \
    'Mulish (internal/admin/static/fonts), SIL Open Font License 1.1' internal/admin/static/fonts/Mulish-OFL.txt \
    'Instrument Sans (internal/admin/static/fonts), SIL Open Font License 1.1' internal/admin/static/fonts/InstrumentSans-OFL.txt \
    'Source Code Pro (internal/admin/static/fonts), SIL Open Font License 1.1' internal/admin/static/fonts/SourceCodePro-OFL.txt \
    'Material Symbols (internal/admin/templates/icons.html), Apache License 2.0' internal/admin/templates/MaterialSymbols-LICENSE.txt \
    >qpkg/shared/THIRD_PARTY_NOTICES
cp LICENSE NOTICE qpkg/shared/

if ! command -v qbuild >/dev/null; then
    # From the QDK's GitHub release, pinned by checksum.
    # In a new directory of our own, so nothing can swap the file between the check and the install.
    deb=$(mktemp -d)/qdk_2.5.3_amd64.deb
    curl -fsSL -o "$deb" "https://github.com/qnap-dev/QDK/releases/download/v2.5.3/${deb##*/}"
    echo "17b3841b7d4590a4ee025844ba583304b5e3c497d9fa8934d5175131d3908022  $deb" | sha256sum -c
    sudo apt-get -o Acquire::Retries=5 update
    sudo apt-get -o Acquire::Retries=5 install -y "$deb"
fi

rm -rf out
# qbuild packs with tar, which records the build user's uid; the NAS keeps it, and there that
# uid can be some unrelated account, which could then rewrite a script root runs. So every
# entry is packed as root's (GNU tar reads TAR_OPTIONS).
TAR_OPTIONS='--owner=0 --group=0 --numeric-owner' qbuild --root qpkg --build-arch x86_64 --build-dir "$PWD/out" --strict
qbuild --query info out/*.qpkg
# The name and version in the built file must be the ones qpkg.cfg sets, not a stale build's.
# Assumes `--query dump` prints the control file's QPKG_NAME="..." and QPKG_VER="..." lines (QPKG-006).
name=$(sed -n 's/^QPKG_NAME="\(.*\)"$/\1/p' qpkg/qpkg.cfg)
ver=$(sed -n 's/^QPKG_VER="\(.*\)"$/\1/p' qpkg/qpkg.cfg)
dump=$(qbuild --query dump out/*.qpkg)
printf '%s\n' "$dump" | grep -q "^QPKG_NAME=\"$name\"" || { echo "built package is not named $name"; exit 1; }
printf '%s\n' "$dump" | grep -q "^QPKG_VER=\"$ver\"" || { echo "built package is not version $ver"; exit 1; }

# Prove the ownership: cut the data archive out of the package at the offsets its own header
# records (`qbuild --extract` truncates it) and fail on any entry that is not root's.
pkg=$(ls out/*.qpkg)
header=$(head -c 8192 "$pkg" | tr -c '[:print:]\n' '.')
script_len=$(printf '%s\n' "$header" | sed -n 's/^script_len=//p')
data_len=$(printf '%s\n' "$header" | grep -o 'f.seek([0-9]*)' | grep -o '[0-9]*')
if [ -z "$script_len" ] || [ -z "$data_len" ]; then
    echo "cannot read the offsets in $pkg"
    exit 1
fi
# the header script, then a fixed 20 KiB control archive, then the data
tail -c +$((script_len + 20480 + 1)) "$pkg" | head -c "$data_len" >out/data.tar.gz
entries=$(tar -tvzf out/data.tar.gz --numeric-owner)
rm -f out/data.tar.gz
not_root=$(printf '%s\n' "$entries" | awk '$2 != "0/0"')
[ -z "$not_root" ] || { printf 'entries in the package not owned by root:\n%s\n' "$not_root"; exit 1; }
echo "every file in $pkg is owned by root"
for f in LICENSE NOTICE THIRD_PARTY_NOTICES; do
    printf '%s\n' "$entries" | awk '{print $NF}' | sed 's|.*/||' | grep -qx "$f" || { echo "$f is not in $pkg"; exit 1; }
done
echo "$pkg has LICENSE, NOTICE and THIRD_PARTY_NOTICES"
