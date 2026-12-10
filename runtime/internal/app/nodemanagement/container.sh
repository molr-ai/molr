# For a selected existing Linux container with a writable /data mount.
set -eu
umask 077
op=$1
id=$2
base="/data/.molr-managed/$id"
if [ -L /data/.molr-managed ] || [ -L "$base" ] || [ -L "$base/data" ] || [ -L "$base/bin" ]; then exit 42; fi
if [ "$op" = stage ]; then
    mkdir -p /data/.molr-managed
    if mkdir "$base" 2>/dev/null; then printf '%s\n' "$id" >"$base/instance"; fi
fi
[ ! -L /data/.molr-managed ] && [ ! -L "$base" ] && [ "$(cat "$base/instance")" = "$id" ] || exit 42
stop_node() {
    [ -f "$base/pid" ] || return 0
    helper="$base/bin/molr"
    if [ -x "$base/next" ]; then helper="$base/next"; fi
    "$helper" sandbox-stop
    rm -f "$base/pid"
}
case "$op" in
stage)
    tmp=$(mktemp -d "$base/staging.XXXXXXXX")
    trap 'rm -rf "$tmp"' EXIT
    cat >"$tmp/package"
    result=$(sha256sum "$tmp/package"); [ "${result%% *}" = "$3" ] || exit 43
    tar -xzf "$tmp/package" -C "$tmp" molr/bin/molr
    mv "$tmp/molr/bin/molr" "$base/next" ;;
apply)
    stop_node
    mkdir -p "$base/bin"
    if [ -f "$base/bin/molr" ]; then cp -p "$base/bin/molr" "$base/previous"; fi
    mv "$base/next" "$base/bin/molr" ;;
start)
    if [ -e "$base/pid" ]; then stop_node; fi
    echo "$$" >"$base/pid"
    export MOLR_MODE=sandbox MOLR_SANDBOX_LOOPBACK=1
    exec "$base/bin/molr" container --data-dir "$base/data" ;;
backup)
    stop_node
    if [ ! -d "$base/backup-$3" ]; then mkdir "$base/backup-$3"; cp -pR "$base/data/private" "$base/backup-$3/private"; cp -p "$base/data/sandbox.json" "$base/backup-$3/sandbox.json"; fi ;;
restore)
    stop_node
    if [ -f "$base/previous" ]; then mv "$base/previous" "$base/bin/molr"; fi
    [ -d "$base/backup-$3/private" ]
    rm -rf "$base/data/private"
    cp -pR "$base/backup-$3/private" "$base/data/private"
    cp -p "$base/backup-$3/sandbox.json" "$base/data/sandbox.json" ;;
uninstall)
    stop_node
    rm -f "$base/bin/molr" "$base/previous" "$base/next"
    if [ "$3" = purge ]; then rm -rf "$base/data/private" "$base"/backup-nm_*; rm -f "$base/data/sandbox.json"; fi ;;
cleanup)
    rm -rf "$base/backup-$3"; rm -f "$base/previous" ;;
*) exit 2 ;;
esac
