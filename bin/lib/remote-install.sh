#!/bin/sh
# Copyright (c) 2025 Smart Site Team
# SPDX-License-Identifier: Apache-2.0
# https://smartsite.top/
# Contact: zkxxa@qq.com, zcwebms@gmail.com
#
# ============================================================
#  ss-rtdb - install a release zip on the server (overwrite-safe, with rollback)
#
#  Usage:
#    sh remote-install.sh <package.zip> [install-root]
#
#  Layout kept on the server (the one the systemd unit expects):
#    <root>/releases/<version>/    unpacked package (backends, admin, bin, start.sh)
#    <root>/current                symlink used by ExecStart and start.sh
#    <root>/admin/dist             shared web console served at /admin/
#    <root>/conf, <root>/rtdb-data shared config and data (never touched)
#
#  Re-installing the same tag overwrites it in place: the service is stopped before the
#  release directory is replaced, so a running binary is never overwritten (that fails
#  with ETXTBSY). When the version check after the restart fails, the previous release is
#  restored and the service is started again.
#
#  Called by bin\upload-rtdb.bat --restart (built-in installer mode) and usable directly:
#    sh remote-install.sh /home/ss-rtdb/incoming/ss-rtdb-v0.2.6-go-linux-amd64.zip /home/ss-rtdb
#
#  Environment:
#    RTDB_UNIT   systemd unit name (default: ss-rtdb)
#    RTDB_PORT   health-check port (default: conf/rtdb-server.json port, else 6180)
#    RTDB_WAIT   seconds to wait for the new version (default: 180; large data roots
#                need 30-60 s or more to replay recovery/WAL before the port opens)
#
#  Exit codes: 0 = installed and verified, 1 = install or verification failed (rolled back),
#              2 = usage error or missing prerequisites.
# ============================================================

set -eu

ZIP=${1:-}
ROOT=${2:-/home/ss-rtdb}
UNIT=${RTDB_UNIT:-ss-rtdb}
WAIT=${RTDB_WAIT:-180}

if [ -z "$ZIP" ]; then
    echo "[ERROR] usage: sh remote-install.sh <package.zip> [install-root]" >&2
    exit 2
fi
if [ ! -f "$ZIP" ]; then
    echo "[ERROR] package archive not found: $ZIP" >&2
    exit 2
fi
if ! command -v unzip >/dev/null 2>&1; then
    echo "[ERROR] unzip is required on the server" >&2
    exit 2
fi

ZIP=$(cd "$(dirname "$ZIP")" && pwd)/$(basename "$ZIP")

TAG=$(unzip -p "$ZIP" ./VERSION.json 2>/dev/null | sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
if [ -z "$TAG" ]; then
    echo "[ERROR] cannot read the version from VERSION.json inside $(basename "$ZIP")" >&2
    exit 2
fi
VERSION=${TAG#v}

PORT=${RTDB_PORT:-}
if [ -z "$PORT" ]; then
    PORT=$(sed -n 's/.*"port"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p' "$ROOT/conf/rtdb-server.json" 2>/dev/null | head -n 1)
fi
if [ -z "$PORT" ]; then
    PORT=6180
fi

RELEASE="$ROOT/releases/$VERSION"
PREVIOUS=$(readlink -f "$ROOT/current" 2>/dev/null || true)
if [ -z "$PREVIOUS" ]; then
    PREVIOUS=$(readlink "$ROOT/current" 2>/dev/null || true)
fi

echo "============================================================"
echo " ss-rtdb - installing $TAG"
echo " archive : $(basename "$ZIP")"
echo " root    : $ROOT"
echo " target  : $RELEASE"
echo " current : ${PREVIOUS:-<none>}"
echo "============================================================"

echo "[1/6] unpacking $(basename "$ZIP")"
mkdir -p "$ROOT/releases"
STAGING="$ROOT/releases/.staging-$$"
rm -rf "$STAGING"
mkdir -p "$STAGING"
unzip -q -o "$ZIP" -d "$STAGING"
if [ -f "$STAGING/backends/go/rtdbctl" ]; then
    chmod +x "$STAGING/backends/go/rtdbctl"
fi
for script in "$STAGING"/bin/*.sh "$STAGING/start.sh"; do
    if [ -f "$script" ]; then
        chmod +x "$script"
    fi
done

HAVE_SYSTEMD=0
if command -v systemctl >/dev/null 2>&1 && systemctl cat "$UNIT.service" >/dev/null 2>&1; then
    HAVE_SYSTEMD=1
fi

echo "[2/6] stopping $UNIT"
if [ "$HAVE_SYSTEMD" = "1" ]; then
    systemctl stop "$UNIT" || true
else
    pkill -f "rtdbctl serve" 2>/dev/null || true
    pkill -f "packages/server/src/main.ts" 2>/dev/null || true
fi

echo "[3/6] replacing $RELEASE"
rm -rf "$RELEASE.old"
if [ -d "$RELEASE" ]; then
    mv "$RELEASE" "$RELEASE.old"
fi
mv "$STAGING" "$RELEASE"

if [ -d "$RELEASE/admin/dist" ]; then
    echo "[4/6] syncing the web console to $ROOT/admin/dist"
    mkdir -p "$ROOT/admin"
    if [ -d "$ROOT/admin/dist" ]; then
        # Move the old tree aside instead of copying over it, so bundles a newer build no
        # longer references do not pile up in the shared directory.
        mv "$ROOT/admin/dist" "$ROOT/admin/dist.bak-$(date +%Y%m%d-%H%M%S)"
    fi
    cp -a "$RELEASE/admin/dist" "$ROOT/admin/dist"
else
    echo "[4/6] no admin/dist in the package - keeping $ROOT/admin/dist"
fi

echo "[5/6] switching current and starting $UNIT"
ln -sfn "$RELEASE" "$ROOT/current"
if [ "$HAVE_SYSTEMD" = "1" ]; then
    systemctl start "$UNIT"
else
    ( cd "$ROOT" && nohup "$ROOT/current/start.sh" >>/tmp/rtdb-install.log 2>&1 & )
fi

echo "[6/6] waiting for $TAG on port $PORT"
VERIFIED=0
ATTEMPT=0
while [ "$ATTEMPT" -lt "$WAIT" ]; do
    BODY=$(curl -s --max-time 2 "http://127.0.0.1:$PORT/api/v1/status" 2>/dev/null || true)
    case "$BODY" in
        *"\"version\":\"$TAG\""*)
            VERIFIED=1
            break
            ;;
    esac
    ATTEMPT=$((ATTEMPT + 1))
    sleep 1
done

if [ "$VERIFIED" != "1" ]; then
    echo "[ERROR] $TAG did not answer on port $PORT within ${WAIT}s - rolling back" >&2
    # Stop the instance first: a slow start may still be replaying the data root and would
    # otherwise keep running the new binary after the symlink has been rolled back.
    if [ "$HAVE_SYSTEMD" = "1" ]; then
        systemctl stop "$UNIT" || true
    else
        pkill -f "rtdbctl serve" 2>/dev/null || true
        pkill -f "packages/server/src/main.ts" 2>/dev/null || true
    fi
    if [ -n "$PREVIOUS" ]; then
        ln -sfn "$PREVIOUS" "$ROOT/current"
    fi
    rm -rf "$RELEASE"
    if [ -d "$RELEASE.old" ]; then
        mv "$RELEASE.old" "$RELEASE"
    fi
    if [ -n "$PREVIOUS" ]; then
        if [ "$HAVE_SYSTEMD" = "1" ]; then
            systemctl start "$UNIT" || true
        else
            ( cd "$ROOT" && nohup "$ROOT/current/start.sh" >>/tmp/rtdb-install.log 2>&1 & )
        fi
    fi
    exit 1
fi

rm -rf "$RELEASE.old"
echo "[OK] $TAG is serving on port $PORT"
if [ -n "$PREVIOUS" ] && [ "$PREVIOUS" != "$RELEASE" ]; then
    echo "[OK] previous release kept at $PREVIOUS for rollback"
else
    echo "[OK] the same tag was overwritten in place; other releases under $ROOT/releases remain usable"
fi
echo "============================================================"
