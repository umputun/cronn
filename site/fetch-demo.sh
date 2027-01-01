#!/bin/sh
# Puts the files the browser demo needs into the directory given as the first argument: the latest cronn release
# for linux/arm64 and the unkernel npm package, a Linux kernel built for the browser. The last step writes the cronn
# version into index.html there; without it the page says that the demo is unavailable.
set -eu

out=$1
releases=https://github.com/umputun/cronn/releases
# the commit is also in two links in docs/demo/index.html, and the browsers it needs are in docs/demo/demo.js
unkernel=0.3.0-261211-8c60aa6
unkernel_sha256=8171889657a74a951d824f1bc9ab8b0347b3f124aa313a3cf4f6acd64ec75a74

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# a release is public for a few minutes before its files are uploaded, and plain --retry does not retry a 404
get() { curl -fsSL --connect-timeout 20 --speed-limit 1 --speed-time 30 --retry 30 --retry-delay 10 --retry-max-time 300 --retry-all-errors "$@"; }
fetch() { get -o "$tmp/$2" "$1"; }

check() {
	if command -v sha256sum >/dev/null; then sum=$(sha256sum "$tmp/$2"); else sum=$(shasum -a 256 "$tmp/$2"); fi
	if [ "${sum%% *}" != "$1" ]; then
		echo "$2: expected checksum '$1', got '${sum%% *}'" >&2
		exit 1
	fi
}

tag=$(get -I -o /dev/null -w '%{url_effective}' "$releases/latest")
tag=${tag##*/}
archive=cronn_${tag}_linux_arm64.tar.gz
fetch "$releases/download/$tag/$archive" "$archive"
fetch "$releases/download/$tag/cronn_${tag#v}_checksums.txt" checksums.txt
check "$(awk -v name="$archive" '$2 == name { print $1 }' "$tmp/checksums.txt")" "$archive"
fetch "https://registry.npmjs.org/unkernel/-/unkernel-$unkernel.tgz" unkernel.tgz
check "$unkernel_sha256" unkernel.tgz

tar -xzf "$tmp/$archive" -C "$tmp" cronn
gzip -9nc "$tmp/cronn" >"$out/cronn.gz"
tar -xzf "$tmp/unkernel.tgz" -C "$tmp"
mkdir -p "$out/unkernel/_chunks"
cd "$tmp/package"
cp LICENSE LICENSE-MIT THIRD-PARTY.md dist/web.mjs dist/unkernel.wasm "$out/unkernel/"
cp dist/_chunks/core.mjs dist/_chunks/client.mjs dist/_chunks/rolldown-runtime.mjs "$out/unkernel/_chunks/"

sed "s|<span id=\"version\">|&$tag|" "$out/index.html" >"$tmp/index.html"
cp "$tmp/index.html" "$out/index.html"
