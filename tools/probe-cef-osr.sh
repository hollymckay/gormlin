#!/bin/sh
# Prove that a windowless CEF process paints with no display, and that a fresh process paints again after one completed: legs of cmd/probe-cef-osr, each its own process in its own bwrap sandbox (pid, network and IPC namespaces, fresh HOME, state and profile, headless ozone, no host bus, device or display socket).
# * Leg "first" and then leg "second" must each print "osr ok: 1 paint", exit 0 and leave no process in their sandbox.
# * A leg's sandbox names its survivors in "osr scope:  <pid>:<comm>" (scope-not-empty) or "osr scope:  empty"; a leg ended before that receipt fails cleanup-unobserved, because no survivor was observed.
# * Leg "second" has no session bus, and its dbus-launch is a fixture whose bus holds org.freedesktop.secrets activation, the state gnome-keyring-daemon leaves when its control socket path overflows sun_path; a start that autolaunches a bus is caught stranded at that rendezvous, then released.
# * Leg "withheld" is given that fixture bus with activation never released; it must fail start naming stage profile-store within the probe's 60 s deadline and exit nonzero.
# * Leg "stalled" is given a loopback TCP session bus whose full accept queue holds the probe's connect in SYN_SENT; start must fail naming stage profile-store and the process must exit within 5 s of that line, because a dial the start deadline cannot end holds the locked thread.
# * Leg "expired" is given that fixture bus and calls Start with a context whose deadline has elapsed while its cancellation is unpublished, so the dial fails on the deadline with Err still nil; start must fail naming stage profile-store and context deadline exceeded and exit nonzero, never fall back to the basic store.
# * Leg "unlooped" calls Start with no main-thread loop running; it must fail start naming stage main-thread-dispatch and exit 1.
# * Leg "second" runs only after leg "first" passed; prints each leg's lines and one "leg <name>: pass" or "leg <name>: FAIL <reasons>"; the last line is "probe-cef-osr: <n> failed", and the exit status is 0 only when n is 0.
# * Needs the SDK of tools/fetch-cef-linux.sh, Go 1.26.x as GORMLIN_PROBE_GO or on PATH, bwrap, dbus-daemon and python3; runs only from a source copy with no .git.
# * GORMLIN_PROBE_STATE names the scratch directory; each leg's outer timeout of 90 s is cleanup only.
set -eu
umask 077

if ! pkg-config --exists x11 xext glib-2.0; then
    printf 'osr fail: pkg-config: x11 xext glib-2.0 not found; install libx11-dev libxext-dev libglib2.0-dev\n'
    exit 2
fi
case "$(uname -s) $(uname -m)" in
    'Linux x86_64') platform='linux-x64' ;;
    'Linux aarch64') platform='linux-arm64' ;;
    *) printf 'osr fail: platform: %s %s is not a pinned Linux platform\n' "$(uname -s)" "$(uname -m)"; exit 2 ;;
esac
repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
if [ -e "$repo_root/.git" ]; then
    printf 'osr fail: isolation: %s holds .git; run from an offline source copy\n' "$repo_root"
    exit 2
fi
for tool in bwrap /usr/bin/dbus-daemon /usr/bin/python3; do
    command -v "$tool" >/dev/null || { printf 'osr fail: isolation: %s not found\n' "$tool"; exit 2; }
done
pin_tool="$repo_root/tools/cef/pin.mjs"
go_bin=${GORMLIN_PROBE_GO:-$(command -v go || true)}
case "$("$go_bin" version 2>/dev/null || true)" in
    'go version go1.26.'*) ;;
    *) printf 'osr fail: go: Go 1.26.x not found at %s; set GORMLIN_PROBE_GO\n' "${go_bin:-<none>}"; exit 2 ;;
esac
state=${GORMLIN_PROBE_STATE:?GORMLIN_PROBE_STATE must name a scratch directory}
case "$state" in /*) ;; *) printf 'osr fail: config: GORMLIN_PROBE_STATE must be absolute\n'; exit 2 ;; esac
sdk=$(node "$pin_tool" sdk-cache-path "$platform")
if ! node "$pin_tool" verify-sdk "$platform" "$sdk" >/dev/null; then
    printf 'osr fail: sdk: %s is missing or does not match tools/cef/pin.json; run tools/fetch-cef-linux.sh\n' "$sdk"
    exit 2
fi

mkdir -p "$state"
binary="$state/probe-cef-osr"
salt=$(node "$pin_tool" cache-salt "$platform")
printf 'osr stage: building %s with %s\n' "$binary" "$("$go_bin" version)"
if ! (cd "$repo_root" && GOFLAGS=-mod=mod GOPROXY=off GOTOOLCHAIN=local CGO_ENABLED=1 \
        CGO_CFLAGS="\"-I$sdk\" -D$salt" "$go_bin" build -trimpath -o "$binary" ./cmd/probe-cef-osr); then
    printf 'osr fail: build: go build ./cmd/probe-cef-osr failed\n'
    exit 2
fi
# CEF resolves its resources beside libcef.so, so Release and Resources share one directory, hard-linked to cost no space.
cef_dir="$state/cef"
rm -rf "$cef_dir"
mkdir "$cef_dir"
cp -al "$sdk/Release/." "$cef_dir/"
cp -al "$sdk/Resources/." "$cef_dir/"

# fixture <dir>: the leg's private bus, whose only activatable name is org.freedesktop.secrets; its stub records the activation and holds until "$dir/release" is written.
fixture() {
    fix=$1
    mkdir -p "$fix/services"
    mkfifo "$fix/release"
    cat > "$fix/bus.conf" <<EOF
<busconfig><type>session</type><listen>unix:dir=/tmp</listen><servicedir>$fix/services</servicedir>
<limit name="service_start_timeout">120000</limit>
<policy context="default"><allow send_destination="*" eavesdrop="true"/><allow eavesdrop="true"/><allow own="*"/></policy></busconfig>
EOF
    printf '[D-BUS Service]\nName=org.freedesktop.secrets\nExec=%s/secrets-stub\n' "$fix" > "$fix/services/org.freedesktop.secrets.service"
    # The stub never claims the name, so the activation stays pending until release or the bus's 120 s service_start_timeout, the limit /usr/share/dbus-1/session.conf sets; the leg's 90 s sandbox ends it first.
    printf '#!/bin/sh\nprintf "%%s\\n" $$ >> %s/activation\nexec cat %s/release\n' "$fix" "$fix" > "$fix/secrets-stub"
    # dbus-launch's output is the address line godbus parses; the daemon's pid goes to the leg's cleanup list.
    printf '#!/bin/sh\nprintf "autolaunch\\n" >> %s/autolaunch\nprintf "DBUS_SESSION_BUS_ADDRESS=%%s\\n" "$(/usr/bin/dbus-daemon --config-file=%s/bus.conf --fork --print-address=1 --print-pid=3 3>>%s/pids)"\n' \
        "$fix" "$fix" "$fix" > "$fix/dbus-launch"
    printf '#!/bin/sh\nprintf "autolaunch-refused\\n" >> %s/autolaunch\nexit 1\n' "$fix" > "$fix/no-dbus-launch"
    chmod 700 "$fix/secrets-stub" "$fix/dbus-launch" "$fix/no-dbus-launch"
    # Linux drops a SYN while a listener's accept queue is full, and listen(0) holds one connection, so after the filler a connect stays in SYN_SENT; the listener writes its port, then holds until killed.
    cat > "$fix/stall-listener.py" <<'EOF'
import os, socket, sys
fix = sys.argv[1]
listener = socket.socket()
listener.bind(("127.0.0.1", 0))
listener.listen(0)
filler = socket.create_connection(listener.getsockname(), timeout=5)
with open(fix + "/port.tmp", "w") as out:
    out.write("%d\n" % listener.getsockname()[1])
os.rename(fix + "/port.tmp", fix + "/port")
with open(fix + "/release") as release:
    release.read(1)
EOF
}

# The sandbox's shell: starts the fixture bus first for leg "withheld", runs the probe, stops the fixture by its recorded pids, then names every process left in this pid namespace.
inner="$state/inner.sh"
cat > "$inner" <<'EOF'
#!/bin/sh
fix=$1 bus=$2 binary=$3
if [ "$bus" = held ]; then
    line=$("$fix/dbus-launch")
    DBUS_SESSION_BUS_ADDRESS=${line#DBUS_SESSION_BUS_ADDRESS=}
    export DBUS_SESSION_BUS_ADDRESS
fi
if [ "$bus" = stalled ]; then
    /usr/bin/python3 -I "$fix/stall-listener.py" "$fix" &
    printf '%s\n' $! >> "$fix/pids"
    tries=0
    while [ ! -s "$fix/port" ] && [ "$tries" -lt 25 ]; do tries=$((tries + 1)); sleep 0.2; done # 25 tries bound the listener's start at 5 s
    read -r port < "$fix/port" || port=0
    DBUS_SESSION_BUS_ADDRESS="tcp:host=127.0.0.1,port=$port"
    export DBUS_SESSION_BUS_ADDRESS
    hex=$(printf '%04X' "$port")
    # The receipt that the probe's own connect is the one held: a socket to the port in state 02, SYN_SENT; 300 tries bound the watch at 60 s.
    (n=0; while [ "$n" -lt 300 ]; do grep -Eq "^ *[0-9]+: [0-9A-F]+:[0-9A-F]+ 0100007F:$hex 02 " /proc/net/tcp && { printf 'syn-sent\n' > "$fix/syn-sent"; exit 0; }; n=$((n + 1)); sleep 0.2; done) &
    printf '%s\n' $! >> "$fix/pids"
fi
status=0
"$binary" --ozone-platform=headless || status=$?
printf 'osr exit: %s\n' "$status"
if [ "$bus" = held ] || [ "$bus" = stalled ]; then # only the fixtures this shell started are stopped; a bus the probe started is the probe's leftover
    for pid in $(cat "$fix/pids" "$fix/activation" 2>/dev/null); do kill "$pid" 2>/dev/null || true; done
fi
tries=0
while :; do
    left=''
    for p in /proc/[0-9]*; do
        pid=${p#/proc/}
        [ "$pid" = 1 ] || [ "$pid" = $$ ] || { read -r comm < "$p/comm" 2>/dev/null && left="$left $pid:$comm"; } || true
    done
    [ -z "$left" ] && break
    tries=$((tries + 1))
    [ "$tries" -lt 25 ] || break
    sleep 0.2 # killed fixture processes take a moment to exit; 25 tries bound the wait at 5 s
done
printf 'osr scope: %s\n' "${left:- empty}"
exit "$status"
EOF
chmod 700 "$inner"

failed=0
# leg <name> <bus: none|autolaunch|held>: one probe process in a fresh sandbox; sets leg_ok=1 only when every check of the leg passed.
leg() {
    name=$1 bus=$2
    run="$state/leg-$name"
    rm -rf "$run"
    mkdir -p "$run/home" "$run/fix"
    fixture "$run/fix"
    if [ "$bus" = autolaunch ]; then launch="$run/fix/dbus-launch"; else launch="$run/fix/no-dbus-launch"; fi
    out="$run.out"
    timeout -k 5 90 bwrap --unshare-all --die-with-parent --new-session --clearenv \
        --ro-bind /usr /usr --symlink usr/bin /bin --symlink usr/sbin /sbin --symlink usr/lib /lib \
        --ro-bind /etc /etc --proc /proc --dev /dev --tmpfs /dev/shm --tmpfs /tmp --tmpfs /run \
        --ro-bind "$launch" /usr/bin/dbus-launch \
        --ro-bind "$repo_root" "$repo_root" --ro-bind "$cef_dir" "$cef_dir" --ro-bind "$binary" "$binary" \
        --ro-bind "$inner" "$inner" --bind "$run" "$run" \
        --setenv PATH /usr/bin --setenv HOME "$run/home" --setenv LANG C.UTF-8 \
        --setenv GORMLIN_PROBE_CEF_DIR "$cef_dir" --setenv GORMLIN_PROBE_STATE "$run" \
        --setenv GORMLIN_PROBE_FIXTURE "$repo_root/cmd/probe-cef-osr/fixture.html" --setenv GORMLIN_PROBE_LEG "$name" \
        /bin/sh "$inner" "$run/fix" "$bus" "$binary" > "$out" 2>&1 &
    pid=$!
    reasons=''
    if [ "$bus" = autolaunch ]; then
        # The probe's own exit or the stub's activation receipt ends this wait; the 90 s sandbox timeout bounds it.
        while kill -0 "$pid" 2>/dev/null && [ ! -s "$run/fix/activation" ]; do sleep 0.2; done
        if [ -s "$run/fix/activation" ]; then
            # The stub holds the activation, so nothing past the profile store can have run yet.
            grep -q '^osr stage: host started' "$out" && reasons="$reasons host-started-while-held"
            [ -e "$run/cef.log" ] && reasons="$reasons cef-initialized-while-held"
            reasons="$reasons start-stranded-on-autolaunched-secret-service"
            timeout 5 sh -c 'printf release > "$1"' sh "$run/fix/release" || true
        fi
    fi
    if [ "$bus" = stalled ]; then
        # The start's failure line or the probe's exit ends this wait; the 90 s sandbox timeout bounds it.
        while kill -0 "$pid" 2>/dev/null && ! grep -q '^osr fail: start' "$out"; do sleep 0.2; done
        tries=0
        while kill -0 "$pid" 2>/dev/null && ! grep -q '^osr exit:' "$out" && [ "$tries" -lt 25 ]; do tries=$((tries + 1)); sleep 0.2; done
        if grep -q '^osr fail: start' "$out" && ! grep -q '^osr exit:' "$out"; then
            reasons="$reasons locked-thread-held-past-start-deadline"
            kill "$pid" 2>/dev/null || true # the sandbox's own timeout process; cleanup only
        fi
    fi
    status=0
    wait "$pid" || status=$?
    grep -a '^osr ' "$out" | head -c 16384
    # Only the sandbox shell's last scope receipt observes cleanup, so a leg that a timeout or a kill ended before that receipt fails cleanup-unobserved, never scope-not-empty; 16384 bytes bound the receipt read.
    scope=$(grep -a '^osr scope:' "$out" | tail -n 1 | head -c 16384)
    # A survivor is named only by an all-digit pid before the first colon, so a malformed receipt such as "7x:worker" fails cleanup-unobserved.
    first=${scope#'osr scope:  '}
    first=${first%%:*}
    case "$scope" in
        'osr scope:  empty') ;;
        'osr scope:  '[0-9]*:*)
            case "$first" in
                *[!0-9]*) reasons="$reasons cleanup-unobserved" ;;
                *) reasons="$reasons scope-not-empty" ;;
            esac ;;
        *) reasons="$reasons cleanup-unobserved" ;;
    esac
    if [ "$bus" = autolaunch ] && grep -qx autolaunch "$run/fix/autolaunch" 2>/dev/null; then reasons="$reasons autolaunched-a-bus"; fi
    if [ "$name" = expired ]; then
        grep -q '^osr stage: start context deadline elapsed .* err=<nil>$' "$out" || reasons="$reasons expiry-not-held-unpublished"
        grep -q '^osr fail: start: .*stage profile-store.*context deadline exceeded$' "$out" || reasons="$reasons start-failure-names-no-profile-store-deadline"
        [ "$status" -ne 0 ] && [ "$status" -lt 124 ] || reasons="$reasons exit-$status"
    elif [ "$bus" = held ] || [ "$bus" = stalled ]; then
        if [ "$bus" = held ]; then
            [ -s "$run/fix/activation" ] || reasons="$reasons secret-service-never-asked"
        else
            [ -s "$run/fix/syn-sent" ] || reasons="$reasons dial-never-stalled"
        fi
        grep -q '^osr fail: start: .*stage profile-store' "$out" || reasons="$reasons start-failure-names-no-profile-store-stage"
        [ "$status" -ne 0 ] && [ "$status" -lt 124 ] || reasons="$reasons exit-$status"
    elif [ "$name" = unlooped ]; then
        grep -q '^osr fail: start: .*stage main-thread-dispatch' "$out" || reasons="$reasons start-failure-names-no-main-thread-dispatch-stage"
        [ "$status" = 1 ] || reasons="$reasons exit-$status"
    else
        grep -q '^osr ok: 1 paint' "$out" || reasons="$reasons no-paint"
        [ "$status" = 0 ] || reasons="$reasons exit-$status"
    fi
    if [ -z "$reasons" ]; then
        printf 'leg %s: pass\n' "$name"
        leg_ok=1
    else
        printf 'leg %s: FAIL%s\n' "$name" "$reasons"
        failed=$((failed + 1))
        leg_ok=0
    fi
}

leg_ok=1
for spec in first:none second:autolaunch withheld:held stalled:stalled expired:held unlooped:none; do
    if [ "$leg_ok" = 1 ] || [ "${spec%%:*}" != second ]; then
        leg "${spec%%:*}" "${spec#*:}"
    else
        printf 'leg %s: FAIL skipped after a failed leg\n' "${spec%%:*}"
        failed=$((failed + 1))
    fi
done
printf 'probe-cef-osr: %s failed\n' "$failed"
[ "$failed" = 0 ]
