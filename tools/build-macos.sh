#!/bin/sh
# Build the Apple Silicon app bundle from this checkout on a Mac.
set -eu

repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$repo_root"
pin_tool="$repo_root/tools/cef/pin.mjs"
pin() { node "$pin_tool" get "$@"; }
if [ "$(uname -s)" != Darwin ] || [ "$(uname -m)" != arm64 ]; then
    printf 'build-macos.sh requires an Apple Silicon Mac\n' >&2
    exit 1
fi
for tool in go npm node curl tar shasum ditto plutil rsync sips iconutil codesign; do
    if ! command -v "$tool" >/dev/null 2>&1; then
        printf 'Required build tool is missing: %s\n' "$tool" >&2
        exit 1
    fi
done
cef_platform='macos-arm64'
cef_sdk=$(node "$pin_tool" sdk-cache-path macos-arm64)
cef_cache_salt=$(node "$pin_tool" cache-salt macos-arm64)
cef_artifact=$(pin "$cef_platform" artifact)
cef_version=$(pin cefVersion)

sh "$repo_root/tools/fetch-cef-macos.sh"
framework="$cef_sdk/Release/Chromium Embedded Framework.framework"
if [ ! -d "$framework" ]; then
    printf 'Pinned CEF framework is missing: %s\n' "$framework" >&2
    exit 1
fi

printf 'Building frontend assets\n'
. "$repo_root/tools/build-nodemodules-guard.sh"
frontend_modules_guard "$repo_root"
if [ "$frontend_npm_ci" = run ]; then
    (cd frontend && npm ci)
fi
(cd frontend && npm run build)
assets="$repo_root/internal/assets/dist"
mkdir -p "$assets"
rsync -a --delete --exclude PLACEHOLDER.txt frontend/dist/ "$assets/"

mkdir -p dist
stage=$(mktemp -d "$repo_root/dist/.gormlin-macos-stage.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT HUP INT TERM
app="$stage/Gormlin.app"
contents="$app/Contents"
mkdir -p "$contents/MacOS" "$contents/Frameworks" "$contents/Resources"
cp tools/macos/Gormlin-Info.plist "$contents/Info.plist"
plutil -lint "$contents/Info.plist"
printf 'APPL????' > "$contents/PkgInfo"
iconset="$stage/Gormlin.iconset"
mkdir -p "$iconset"
icon_source="$repo_root/tools/icons/gormlin-1024.png"
for spec in '16|16x16' '32|16x16@2x' '32|32x32' '64|32x32@2x' \
            '128|128x128' '256|128x128@2x' '256|256x256' \
            '512|256x256@2x' '512|512x512'; do
    pixels=${spec%%|*}
    name=${spec#*|}
    sips -z "$pixels" "$pixels" "$icon_source" \
        --out "$iconset/icon_$name.png" >/dev/null
done
cp "$icon_source" "$iconset/icon_512x512@2x.png"
iconutil -c icns "$iconset" -o "$contents/Resources/Gormlin.icns"
test -s "$contents/Resources/Gormlin.icns"
ditto "$framework" "$contents/Frameworks/Chromium Embedded Framework.framework"
# Chromium's RLZ reads Google Chrome's brand file and, with a managed Chrome's
# brand, pings Google and writes Chrome's RLZ store. Removing the brand-file
# paths leaves the brand empty, which turns RLZ off (tools/cefnobrand).
go run ./tools/cefnobrand "$contents/Frameworks/Chromium Embedded Framework.framework/Chromium Embedded Framework"
# CEF 158.0.7 never scrolls to a find match; its copy here is corrected.
go run ./tools/ceffindscroll macos-arm64 "$contents/Frameworks/Chromium Embedded Framework.framework/Chromium Embedded Framework"

. "$repo_root/tools/build-source-identity.sh"
set_build_source_identity "$repo_root"
cef_build=$(cat "$cef_sdk/.pin")
if [ "$cef_build" != "$cef_artifact" ]; then
    printf 'CEF SDK pin does not match tools/cef/pin.json: %s\n' "$cef_sdk/.pin" >&2
    exit 1
fi
build_time=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
# Keep the Mach-O symbol table (no -s): macOS crash reports (.ips) name a
# frame only from it, and a stripped build left 37 of 39 gormlin frames bare.
# -w still drops DWARF; Go's own panic traces never needed either.
ldflags="-w -X github.com/jeffpierce/gormlin/internal/assets.BuildVersion=$build_version -X github.com/jeffpierce/gormlin/internal/assets.BuildTime=$build_time -X github.com/jeffpierce/gormlin/internal/assets.BuildCommit=$build_commit -X github.com/jeffpierce/gormlin/internal/assets.CEFBuild=$cef_build"
expected_macos=$(pin "$cef_platform" minimumOS)
if ! min_macos=$(plutil -extract LSMinimumSystemVersion raw tools/macos/Gormlin-Info.plist 2>/dev/null); then
    printf 'LSMinimumSystemVersion missing or malformed in tools/macos/Gormlin-Info.plist\n' >&2
    exit 1
fi
if [ "$min_macos" != "$expected_macos" ]; then
    printf 'App minimum macOS %s does not match pinned CEF minimum %s.\n' "$min_macos" "$expected_macos" >&2
    exit 1
fi
case "$min_macos" in
    ''|*[!0-9.]*|.*|*..*|*.)
        printf 'LSMinimumSystemVersion missing or malformed in tools/macos/Gormlin-Info.plist\n' >&2
        exit 1
        ;;
    *.*) ;;
    *)
        printf 'LSMinimumSystemVersion missing or malformed in tools/macos/Gormlin-Info.plist\n' >&2
        exit 1
        ;;
esac
printf 'Deployment target: %s\n' "$min_macos"
printf 'Building Gormlin for darwin/arm64 with CEF %s (%s)\n' "$cef_version" "$cef_build"
# Go's build cache keys cgo compiler options, but not arbitrary environment
# such as MACOSX_DEPLOYMENT_TARGET. Put the deployment target in both compile
# and link flags so stdlib/cgo and this package are rebuilt for 13.0. Append
# instead of replacing operator-supplied flags.
# Go splits CGO_CFLAGS honoring quotes only around a whole field, so quote the
# entire -I argument; -I"path" passes literal quote characters to clang.
cgo_cflags="\"-I$cef_sdk\" -D$cef_cache_salt ${CGO_CFLAGS:-} -mmacosx-version-min=$min_macos"
cgo_ldflags="${CGO_LDFLAGS:-} -mmacosx-version-min=$min_macos"
MACOSX_DEPLOYMENT_TARGET="$min_macos" CGO_CFLAGS="$cgo_cflags" CGO_LDFLAGS="$cgo_ldflags" \
    CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$ldflags" -o "$contents/MacOS/gormlin" ./cmd/gormlin
# CEF selects a separate .app bundle for each macOS subprocess type. The same
# executable enters cef.Bootstrap first and exits before host configuration.
# Keep names and bundle identifier suffixes aligned with CEF_HELPER_APP_SUFFIXES.
for variant in 'base||' 'alerts| (Alerts)|.alerts' 'gpu| (GPU)|.gpu' 'plugin| (Plugin)|.plugin' 'renderer| (Renderer)|.renderer'; do
    suffix=$(printf '%s' "$variant" | cut -d '|' -f 2)
    id_suffix=$(printf '%s' "$variant" | cut -d '|' -f 3)
    helper_name="Gormlin Helper$suffix"
    helper="$contents/Frameworks/$helper_name.app/Contents"
    mkdir -p "$helper/MacOS"
    sed -e "s/com.spectrumgamecreations.gormlin.helper</com.spectrumgamecreations.gormlin.helper$id_suffix</" \
        -e "s/Gormlin Helper</$helper_name</g" \
        tools/macos/Gormlin-Helper-Info.plist > "$helper/Info.plist"
    plutil -lint "$helper/Info.plist"
    printf 'APPL????' > "$helper/PkgInfo"
    ditto "$contents/MacOS/gormlin" "$helper/MacOS/$helper_name"
    chmod 755 "$helper/MacOS/$helper_name"
done
chmod 755 "$contents/MacOS/gormlin"

# Stamp the build into every bundle before signing seals it. CFBundleVersion
# must be one to three period-separated integers: LaunchServices compares it
# when several copies share the bundle id ("open -b", a notification click that
# launches Gormlin) and a non-numeric value leaves that choice undefined. It is
# this build's UTC build time (the BuildTime --version reports) as
# YYYY.MMDD.HHMM with leading zeros dropped, so a newer build compares newer.
# The full identity (--version, the window title) goes in GormlinBuildIdentity
# and in Resources/Credits.html, which About Gormlin shows under the version.
# CFBundleShortVersionString is MAJOR.MINOR.PATCH from the build version
# (0.9.677+30750bc7 reports 0.9.677).
bundle_number() {
    trimmed=$(printf '%s' "$1" | sed 's/^0*//')
    printf '%s' "${trimmed:-0}"
}
bundle_build="$(bundle_number "$(printf '%s' "$build_time" | cut -c 1-4)").$(bundle_number "$(printf '%s' "$build_time" | cut -c 6-7,9-10)").$(bundle_number "$(printf '%s' "$build_time" | cut -c 12-13,15-16)")"
case "$bundle_build" in
    *[!0-9.]*|*..*|.*|*.)
        printf 'Build time %s did not yield a numeric CFBundleVersion: %s\n' "$build_time" "$bundle_build" >&2
        exit 1
        ;;
esac
build_identity=$(printf '%s' "$build_version" | tr -c '0-9A-Za-z.+_-' '-')
short_version=$(bundle_short_version "$build_version")
for stamped_plist in "$contents/Info.plist" "$contents"/Frameworks/Gormlin\ Helper*.app/Contents/Info.plist; do
    test -f "$stamped_plist"
    plutil -replace CFBundleVersion -string "$bundle_build" "$stamped_plist"
    plutil -replace CFBundleShortVersionString -string "$short_version" "$stamped_plist"
    plutil -replace GormlinBuildIdentity -string "$build_identity" "$stamped_plist"
    plutil -replace GormlinBuildCommit -string "$build_commit" "$stamped_plist"
    plutil -replace GormlinCEFBuild -string "$cef_build" "$stamped_plist"
    plutil -lint "$stamped_plist"
done
credits_cef=$(printf '%s' "$cef_build" | tr -c '0-9A-Za-z.+_-' '-')
printf '<p style="font: 11px -apple-system; text-align: center">Build %s<br>CEF %s<br>Built %s</p>\n' \
    "$build_identity" "$credits_cef" "$build_time" > "$contents/Resources/Credits.html"
printf 'Bundle build: %s (%s), identity %s\n' \
    "$(plutil -extract CFBundleShortVersionString raw "$contents/Info.plist")" \
    "$(plutil -extract CFBundleVersion raw "$contents/Info.plist")" \
    "$(plutil -extract GormlinBuildIdentity raw "$contents/Info.plist")"

# Sign nested code from the inside out so macOS seals the completed bundle
# resources. GORMLIN_MACOS_SIGN_IDENTITY names a Developer ID Application
# identity (for example "Developer ID Application: Name (TEAMID)"). With no
# identity the build is ad-hoc signed and the Keychain knows it only by its
# cdhash; each build then recreates the browser profile's Keychain item itself
# from Gormlin's own copy before CEF starts (package safestorage), so no build
# asks for the login password. The cef.host.start receipt names the item.
sign_identity=${GORMLIN_MACOS_SIGN_IDENTITY:-}
if [ -n "$sign_identity" ]; then
    printf 'Signing with identity: %s\n' "$sign_identity"
else
    printf 'GORMLIN_MACOS_SIGN_IDENTITY is not set: ad-hoc signing\n'
fi
sign_code() {
    if [ -n "$sign_identity" ]; then
        codesign --force --sign "$sign_identity" --timestamp "$1"
    else
        codesign --force --sign - --timestamp=none "$1"
    fi
}
cef_framework="$contents/Frameworks/Chromium Embedded Framework.framework"
# Sign whatever dylibs the pinned CEF framework ships. The set changes across
# CEF milestones (CEF154 dropped libEGL/libGLESv2 and added libcef_sandbox and
# libvulkan), so a fixed list breaks every upgrade.
cef_library_count=0
for cef_library in "$cef_framework"/Libraries/*.dylib; do
    test -f "$cef_library" || continue
    printf 'Signing CEF library %s\n' "$(basename -- "$cef_library")"
    sign_code "$cef_library"
    cef_library_count=$((cef_library_count + 1))
done
if [ "$cef_library_count" -eq 0 ]; then
    printf 'No CEF dylibs found under %s/Libraries\n' "$cef_framework" >&2
    exit 1
fi
sign_code "$cef_framework/Chromium Embedded Framework"
sign_code "$cef_framework"
for helper_app in "$contents"/Frameworks/Gormlin\ Helper*.app; do
    test -d "$helper_app"
    helper_executable_found=false
    for helper_executable in "$helper_app"/Contents/MacOS/*; do
        test -f "$helper_executable"
        sign_code "$helper_executable"
        helper_executable_found=true
    done
    if [ "$helper_executable_found" != true ]; then
        printf 'No helper executable found in %s\n' "$helper_app" >&2
        exit 1
    fi
    sign_code "$helper_app"
done
sign_code "$contents/MacOS/gormlin"
sign_code "$app"

# Deep verification is useful here: signing above is deliberately explicit
# and inside out, while this confirms the full nested-code tree after sealing.
codesign --verify --strict --verbose=2 "$cef_framework"
for helper_app in "$contents"/Frameworks/Gormlin\ Helper*.app; do
    codesign --verify --strict --verbose=2 "$helper_app"
done
codesign --verify --deep --strict --verbose=2 "$app"

output="$repo_root/dist/Gormlin.app"
if [ -e "$output" ]; then
    backup="$repo_root/dist/Gormlin.previous.$(date -u '+%Y%m%dT%H%M%SZ').$$.app"
    mv -- "$output" "$backup"
    printf 'Previous app retained at %s\n' "$backup"
fi
mv -- "$app" "$output"
printf 'Built %s\n' "$output"
printf 'Launch with: open %s\n' "$output"
