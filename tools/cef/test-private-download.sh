#!/bin/sh
# Exercise the production download hooks with in-process CEF C-API doubles.
# Linux; needs a pinned CEF SDK and X11/Xext headers but no renderer/display.
set -eu
sdk=${1:?usage: test-private-download.sh /path/to/cef-sdk}
case "$sdk" in /*) ;; *) sdk="$PWD/$sdk";; esac
root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$root"
# CPPFLAGS/CFLAGS may supply the X11 headers on nonstandard SDK setups.
# shellcheck disable=SC2086
"${CC:-cc}" ${CPPFLAGS:-} ${CFLAGS:-} -std=c11 -D_GNU_SOURCE \
  -DCEF_API_VERSION=CEF_API_VERSION_LAST -I"$sdk" -Iinternal/browser/cef \
  -ffunction-sections -fdata-sections -Wl,--gc-sections \
  tools/cef/test-private-download.c \
  internal/browser/cef/shim_download.c \
  internal/browser/cef/shim_download_save_as.c \
  internal/browser/cef/shim_attachment_download.c \
  internal/browser/cef/shim_context_menu_filter.c \
  internal/browser/cef/shim_context_menu_effect.c \
  internal/browser/cef/shim_context_menu_search.c \
  -o "$tmp/test-private-download"
"$tmp/test-private-download"
