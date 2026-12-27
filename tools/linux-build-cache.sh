# Sourced by build-linux.sh. Only workspaces created with this lifecycle
# carry the lock file. Older snapshots may contain hand-edited sources.
remove_build_workspace() {
    case "$1" in
        "$cache_root"/gormlin-linux-build-????????T??????Z-??????) ;;
        *) printf 'Unexpected Linux build path %s\n' "$1" >&2; return 1 ;;
    esac
    [ "$(CDPATH= cd -- "$1" && pwd -P)" = "$1" ] || return 1
    printf 'Removing disposable Linux build %s\n' "$1"
    rm -rf --one-file-system -- "$1"
}

prune_linux_builds() (
    cd "$cache_root"
    # Serialize publishers. Each builder holds its own lock through exit,
    # including while it waits for publication.
    exec 8< .
    flock 8
    kept_previous=
    for dir in gormlin-linux-build-????????T??????Z-??????; do
        case "$dir" in *[!a-zA-Z0-9-]*) continue ;; esac
        [ ! -L "$dir" ] && [ -f "$dir/.gormlin-build-lock" ] || continue
        stat -c "%y $dir" "$dir/.gormlin-build-lock"
    done | sort -r | while read -r day clock zone dir; do
        old="$cache_root/$dir"
        [ "$old" != "$workspace" ] || continue
        [ ! -L "$old" ] && [ -f "$old/.gormlin-build-lock" ] || continue
        if [ -d "$old/package" ] && [ -z "${kept_previous:-}" ]; then
            kept_previous=yes
            continue
        fi
        (
            flock -n 7 || exit 0
            for exe in /proc/[0-9]*/exe; do
                if [ "$exe" -ef "$old/package/Gormlin/gormlin" ]; then
                    printf 'Keeping running Linux build %s\n' "$old"
                    exit 0
                fi
            done
            remove_build_workspace "$old"
        ) 7< "$old"
    done
)

manage_build_workspace() {
    [ "$(CDPATH= cd -- "$workspace" && pwd -P)" = "$workspace" ] || exit 1
    exec 9< "$workspace"
    flock 9
    trap 'remove_build_workspace "$workspace"' EXIT
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    # Lock the directory before making this build visible to pruning.
    touch "$workspace/.gormlin-build-lock"
}

publish_linux_package() {
    [ "$(CDPATH= cd -- "$workspace" && pwd -P)" = "$workspace" ] || exit 1
    rm -rf --one-file-system -- "$workspace/source"
    touch "$workspace/.gormlin-build-lock"
    mv -T -- "$workspace/staging" "$workspace/package"
    trap - EXIT HUP INT TERM
    package="$workspace/package/Gormlin"
    prune_linux_builds
}
