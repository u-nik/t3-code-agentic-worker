#!/usr/bin/env bash
# Turn a folder with .deb files into a signed apt repository (flat layout),
# next to its public key and a ready-made .sources file.
#
# Signs with the default secret key of the GnuPG home. Needs apt-utils and gpg.
#
# ponytail: the repository holds the latest release only; older .deb files are
# on the GitHub releases.
set -euo pipefail

dir="${1:?usage: apt-repo.sh <dir> <url>}"
url="${2:?usage: apt-repo.sh <dir> <url>}"
cd "$dir"

rm -f Packages InRelease
apt-ftparchive packages . >Packages
apt-ftparchive \
  -o APT::FTPArchive::Release::Origin=t3aw \
  -o APT::FTPArchive::Release::Label=t3aw \
  -o APT::FTPArchive::Release::Architectures="amd64 arm64" \
  release . | gpg --batch --yes --clearsign --output InRelease
gpg --batch --yes --export --output t3aw.gpg
cat >t3aw.sources <<SOURCES
Types: deb
URIs: $url
Suites: ./
Signed-By: /etc/apt/keyrings/t3aw.gpg
SOURCES
