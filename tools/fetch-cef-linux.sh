#!/bin/sh
# Fetch the pinned Linux CEF distribution for this machine (x86_64 or aarch64) into an isolated build tree.
set -eu

case "$(uname -s) $(uname -m)" in
    'Linux x86_64') platform='linux-x64' ;;
    'Linux aarch64') platform='linux-arm64' ;;
    *)
        printf 'fetch-cef-linux.sh requires Linux x86_64 or aarch64\n' >&2
        exit 1
        ;;
esac
for tool in curl tar sha1sum sha256sum node; do
    command -v "$tool" >/dev/null 2>&1 || { printf 'Required CEF fetch tool is missing: %s\n' "$tool" >&2; exit 1; }
done

repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
pin_tool="$repo_root/tools/cef/pin.mjs"
pin() { node "$pin_tool" get "$@"; }
destination=$(node "$pin_tool" sdk-cache-path "$platform")
sdk_cache_root=$(dirname -- "$destination")
build=$(pin "$platform" artifact)
archive_name=$(pin "$platform" archive)
expected_sha1=$(pin "$platform" checksums.sha1)
expected_sha256=$(pin "$platform" checksums.sha256)
expected_bytes=$(pin "$platform" archiveBytes)
url=$(pin "$platform" url)
home_root=$(CDPATH= cd -- "$HOME" && pwd -P)
cache_root="$home_root/.cache"
case "$repo_root" in
    "$cache_root"/gormlin-linux-build-*/source) ;;
    *)
        printf 'Refusing to fetch CEF outside an isolated build workspace: %s\n' "$repo_root" >&2
        exit 1
        ;;
esac

# The source snapshot is disposable, but its parent path must be physical too.
# In particular, never follow a symlink while placing the SDK in the user cache.
workspace=${repo_root%/source}
if [ -L "$cache_root" ] || [ ! -d "$cache_root" ] || \
   [ -L "$workspace" ] || [ ! -d "$workspace" ] || \
   [ "$(CDPATH= cd -- "$workspace" && pwd -P)" != "$workspace" ] || \
   [ -L "$repo_root" ] || [ ! -d "$repo_root" ] || \
   [ "$(CDPATH= cd -- "$repo_root" && pwd -P)" != "$repo_root" ]; then
    printf 'Refusing non-physical Linux build snapshot ancestry: %s\n' "$repo_root" >&2
    exit 1
fi

for cache_dir in "$cache_root/gormlin" "$sdk_cache_root"; do
    if [ -e "$cache_dir" ] && { [ -L "$cache_dir" ] || [ ! -d "$cache_dir" ] || [ "$(CDPATH= cd -- "$cache_dir" && pwd -P)" != "$cache_dir" ]; }; then
        printf 'Refusing non-physical CEF SDK cache directory: %s\n' "$cache_dir" >&2
        exit 1
    fi
    [ -d "$cache_dir" ] || mkdir "$cache_dir"
done
if [ -L "$destination" ]; then
    printf 'Refusing symlink CEF destination: %s\n' "$destination" >&2
    exit 1
fi
pin_file="$destination/.pin"
sha_file="$destination/.archive.sha1"
library="$destination/Release/libcef.so"
if [ -e "$destination" ]; then
    if [ -f "$pin_file" ] && [ "$(cat "$pin_file")" = "$build" ] && \
       [ -f "$sha_file" ] && [ "$(cat "$sha_file")" = "$expected_sha1" ] && \
       [ -f "$library" ] && [ -d "$destination/Resources" ] && \
       [ -d "$destination/Resources/locales" ] && \
       [ -f "$destination/Resources/icudtl.dat" ]; then
        node "$pin_tool" verify-sdk "$platform" "$destination"
        exit 0
    fi
    printf 'Refusing existing mismatched or incomplete CEF tree: %s\n' "$destination" >&2
    exit 1
fi

scratch=$(mktemp -d "$sdk_cache_root/.cef-linux.XXXXXX")
cleanup_scratch() {
    if [ -n "${scratch:-}" ] && [ ! -L "$scratch" ] && [ -d "$scratch" ] && \
       [ "$(CDPATH= cd -- "$scratch" && pwd -P)" = "$scratch" ] && \
       [ "${scratch%/*}" = "$sdk_cache_root" ]; then
        rm -rf -- "$scratch"
    fi
}
trap cleanup_scratch EXIT HUP INT TERM
archive="$scratch/$archive_name"
sidecar="$archive.sha1"
printf 'Fetching %s\n' "$url"
curl --fail --location --silent --show-error --output "$archive" "$url"
curl --fail --location --silent --show-error --output "$sidecar" "$url.sha1"
published_sha1=$(awk 'NR == 1 { print tolower($1) }' "$sidecar")
actual_sha1=$(sha1sum "$archive" | awk '{ print tolower($1) }')
actual_sha256=$(sha256sum "$archive" | awk '{ print tolower($1) }')
actual_bytes=$(wc -c < "$archive" | tr -d '[:space:]')
if [ "$published_sha1" != "$expected_sha1" ] || [ "$actual_sha1" != "$expected_sha1" ] || \
   [ "$actual_sha256" != "$expected_sha256" ] || [ "$actual_bytes" != "$expected_bytes" ]; then
    printf 'CEF archive metadata mismatch: expected %s bytes SHA-1 %s SHA-256 %s; sidecar=%s archive SHA-1=%s SHA-256=%s\n' \
        "$expected_bytes" "$expected_sha1" "$expected_sha256" "$published_sha1" "$actual_sha1" "$actual_sha256" >&2
    exit 1
fi
printf 'CEF archive SHA-1/SHA-256 and byte count verified: %s / %s / %s\n' "$actual_sha1" "$actual_sha256" "$actual_bytes"

tar -xjf "$archive" -C "$scratch"
extracted="$scratch/$build"
if [ ! -f "$extracted/Release/libcef.so" ] || \
   [ ! -d "$extracted/Resources/locales" ] || \
   [ ! -f "$extracted/Resources/icudtl.dat" ] || \
   [ ! -f "$extracted/include/cef_api_versions.h" ] || \
   [ ! -f "$extracted/LICENSE.txt" ] || [ ! -f "$extracted/CREDITS.html" ]; then
    printf 'CEF archive lacks required Linux runtime files\n' >&2
    exit 1
fi
printf '%s' "$build" > "$extracted/.pin"
printf '%s' "$actual_sha1" > "$extracted/.archive.sha1"
printf '%s' "$actual_sha256" > "$extracted/.archive.sha256"
node "$pin_tool" verify-sdk "$platform" "$extracted"
if [ -L "$sdk_cache_root" ] || [ "$(CDPATH= cd -- "$sdk_cache_root" && pwd -P)" != "$sdk_cache_root" ] || \
   [ -e "$destination" ] || [ -L "$destination" ]; then
    printf 'CEF destination changed during fetch; refusing install: %s\n' "$destination" >&2
    exit 1
fi
mv -- "$extracted" "$destination"
printf 'CEF ready: %s\n' "$destination"
printf 'libcef.so bytes: %s\n' "$(wc -c < "$library")"
