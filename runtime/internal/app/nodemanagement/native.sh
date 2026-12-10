# Executed with a program-generated instance ID and fixed operation.
set -eu
umask 077
op=$1
id=$2
parent="$HOME/.local/share/molr-managed"
base="$parent/$id"
name="molr-node-$id"
program="$base/program/node-$id"
record="$program/installation.json"
setup="$program/bin/molr-setup"
if [ -L "$HOME/.local" ] || [ -L "$HOME/.local/share" ] || [ -L "$parent" ] || [ -L "$base" ]; then exit 42; fi
if [ "$op" = stage ]; then
    mkdir -p "$parent"
    if mkdir "$base" 2>/dev/null; then printf '%s\n' "$id" >"$base/instance"; fi
fi
[ ! -L "$base" ] && [ -f "$base/instance" ] && [ "$(cat "$base/instance")" = "$id" ] || exit 42
case "$op" in
stage)
    digest=$3
    dest="$base/$digest"
    rm -f "$base/prepare-policy"
    if [ ! -f "$dest/molr/release.json" ]; then
        tmp=$(mktemp -d "$base/staging.XXXXXXXX")
        trap 'rm -rf "$tmp"' EXIT
        cat >"$tmp/package"
        if command -v sha256sum >/dev/null; then result=$(sha256sum "$tmp/package"); else result=$(shasum -a 256 "$tmp/package"); fi
        [ "${result%% *}" = "$digest" ] || exit 43
        tar -xzf "$tmp/package" -C "$tmp"
        rm "$tmp/package"
        mv "$tmp" "$dest"
        trap - EXIT
    else
        cat >/dev/null
    fi ;;
apply)
    digest=$3
    set --
    if [ -f "$base/prepare-policy" ]; then set -- --install-deps; fi
    "$base/$digest/molr/bin/molr-setup" --mode sandbox --name "$name" --program-root "$base/program" --sandbox-loopback --non-interactive --yes "$@"
    printf '%s\n' "$digest" >"$base/current.tmp"
    mv "$base/current.tmp" "$base/current" ;;
backup)
    if [ ! -f "$base/before-$3.tar.gz" ]; then
        "$setup" backup --keep-stopped --non-interactive --yes --output "$base/before-$3.tar.gz"
    fi ;;
restore)
    "$base/$4/molr/bin/molr-setup" restore --record "$record" --archive "$base/before-$3.tar.gz" --overwrite --non-interactive --yes ;;
uninstall)
    if [ ! -f "$record" ]; then [ ! -e "$program/bin/molr" ] && [ "$3" = purge ] || exit 42; else
    if [ ! -x "$setup" ]; then
        digest=${4:-}; if [ -z "$digest" ]; then digest=$(cat "$base/current"); fi
        case "$digest" in *[!a-f0-9]*|'') exit 42;; esac
        setup="$base/$digest/molr/bin/molr-setup"
    fi
    if [ "$3" = purge ]; then
        "$setup" uninstall --record "$record" --purge --non-interactive --yes
        [ ! -e "$record" ]
    else
        "$setup" uninstall --record "$record" --non-interactive --yes
        [ -f "$record" ] && [ ! -e "$program/bin/molr" ]
    fi
    fi
    for dir in "$base"/*; do
        h=${dir##*/}; [ "${#h}" = 64 ] || continue
        case "$h" in *[!a-f0-9]*) continue;; esac
        [ -d "$dir/molr/bin" ] && [ ! -L "$dir" ] && [ ! -L "$dir/molr" ] && [ ! -L "$dir/molr/bin" ] || continue
        rm -f "$dir/molr/bin/molr" "$dir/molr/bin/molr-setup" "$dir/molr/release.json" "$dir/molr/LICENSE" "$dir/molr/THIRD_PARTY_NOTICES.md"
        rmdir "$dir/molr/bin" "$dir/molr" "$dir" 2>/dev/null || true
    done
    rm -f "$base"/before-nm_*.tar.gz "$base/prepare-policy" "$base/current" ;;
cleanup)
    rm -f "$base/before-$3.tar.gz" ;;
*) exit 2 ;;
esac
