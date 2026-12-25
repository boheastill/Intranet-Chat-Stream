#!/usr/bin/env bash
# Put one commit into production, or leave production as it was.
#
#   ops/deploy.sh <ssh-host> [commit]        commit defaults to HEAD
#
# - It ships the commit, not the folder: uncommitted edits never go live.
# - The new version has to prove itself after the restart. If it does not, the
#   previous one (kept in .prev/) is put back.
# - Going back later is the same command with an older commit.
# - Messages and settings (files/, config.json, ics.env) are never touched.
#
# Needs git, ssh and Go here (Windows: run it in Git Bash), systemd and sudo there.
# Settings: GO=/path/to/go   ICS_DIR=/home/admin/ics   TARGET=linux/amd64
set -euo pipefail
cd "$(dirname "$0")/.."

HOST="${1:?usage: ops/deploy.sh <ssh-host> [commit]}"
COMMIT="$(git rev-parse --short "${2:-HEAD}^{commit}")"
DIR="${ICS_DIR:-/home/admin/ics}"
TARGET="${TARGET:-linux/amd64}"
GO="${GO:-go}"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
mkdir "$WORK/src" "$WORK/out"

echo "[1/4] test $COMMIT"
git -c core.autocrlf=false archive "$COMMIT" | tar -xf - -C "$WORK/src"
(cd "$WORK/src" && "$GO" vet ./... && "$GO" test ./...)

echo "[2/4] build for $TARGET"
(cd "$WORK/src" && CGO_ENABLED=0 GOOS="${TARGET%/*}" GOARCH="${TARGET#*/}" "$GO" build \
    -trimpath -ldflags "-X ics/bus.buildVersion=$COMMIT" -o "$WORK/out/ics" .)
cp -R "$WORK/src/static" "$WORK/out/static"

echo "[3/4] upload to $HOST:$DIR"
tar -C "$WORK/out" -czf - ics static |
    ssh "$HOST" "cd '$DIR' && rm -rf .next && mkdir .next && tar -xzf - -C .next"

echo "[4/4] switch over"
ssh "$HOST" "cd '$DIR' && COMMIT='$COMMIT' bash -s" <<'REMOTE'
set -euo pipefail
trap 'rm -rf .next' EXIT
port=$(sed -n 's/.*"port": *\([0-9][0-9]*\).*/\1/p' config.json)

# use <folder>: run the version stored there. Renaming a file into place works
# while the old binary is still running; writing over it would not.
use() {
    rm -rf ics.new static.new
    cp "$1/ics" ics.new
    chmod 755 ics.new
    cp -R "$1/static" static.new
    mv -f ics.new ics
    rm -rf static
    mv static.new static
    sudo systemctl restart ics
}

# works: the page is served, the messages are not open to everyone, and it is
# still the same process a few seconds later (that is, not crashing in a loop).
works() {
    local pid
    for _ in 1 2 3 4 5 6 7 8 9 10; do
        sleep 1
        pid=$(systemctl show -p MainPID --value ics)
        curl -fsS -m 5 "http://127.0.0.1:${port:-8666}/" 2>/dev/null | cmp -s - static/index.html || continue
        [ "$(curl -s -m 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${port:-8666}/api/list")" = 401 ] || continue
        sleep 5
        [ "$(systemctl show -p MainPID --value ics)" = "$pid" ]
        return
    done
    return 1
}

rm -rf .prev
mkdir .prev
cp -Rp ics static .prev/
use .next
if works; then
    echo "live: $COMMIT"
    exit 0
fi
echo "$COMMIT does not work. Its last words:" >&2
sudo journalctl -u ics -n 20 --no-pager -o cat >&2 || true
use .prev
if works; then echo "the previous version is back" >&2; else echo "THE PREVIOUS VERSION DOES NOT WORK EITHER" >&2; fi
exit 1
REMOTE
