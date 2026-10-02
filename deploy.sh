#!/usr/bin/env bash
#
# Ship classics to the server. Run from this directory: ./deploy.sh
#
# The host address is read from the sibling infra repo rather than hardcoded, so
# rebuilding the server needs no edit here. The cost is that a standalone clone
# of this repo can build and run but cannot deploy: it needs ../infra checked
# out, `terraform init` run, and HCP credentials present.
#
# ONE-TIME SERVER SETUP, none of which this script does, and none of which
# survives a server rebuild:
#
#   1. The data directory, owned by the container's unprivileged uid. cloud-init
#      does NOT create this, and without it the container restart-loops on
#      "unable to open database file":
#
#        sudo mkdir -p /var/lib/classics
#        sudo chown 10001:10001 /var/lib/classics
#
#      The uid is numeric because the image is scratch and has no /etc/passwd.
#
#   2. The environment file, which exists only on the server and is in no
#      repository. Copy .env.example to /opt/classics/.env and fill it in:
#
#        sudo mkdir -p /opt/classics
#        sudo install -o "$USER" -m 600 /dev/null /opt/classics/.env
#        # then edit it; CLASSICS_SECRET wants `openssl rand -hex 32`
#
#      The rsync below EXCLUDES .env precisely so a deploy cannot clobber it.
#
#   3. DNS and routing, in ../infra: add `classics` to local.web_records in
#      dns.tf and apply, CONFIRM THE NAME RESOLVES against the authoritative
#      nameserver, then add the site block to Caddyfile and run ../infra/deploy.sh.
#      Caddy asks Let's Encrypt for a certificate the moment the hostname
#      appears in its config and failed validations are rate-limited to five per
#      hostname per hour, so check first:
#
#        dig +short @hydrogen.ns.hetzner.com classics.leonardzimdars.com A
#
# BACKUP. The database is one file. Take the -wal alongside it or you lose the
# most recent writes:
#
#   scp "$USER@$HOST:/var/lib/classics/classics.db*" ./backup/
#
set -euo pipefail
cd "$(dirname "$0")"

INFRA_DIR="../infra"
REMOTE_DIR="/opt/classics"
PORT=8082
URL="https://classics.leonardzimdars.com"

if [[ ! -d "$INFRA_DIR" ]]; then
	echo "error: $INFRA_DIR is missing. Deploying reads the server address from" >&2
	echo "       Terraform state, so the infra repo must be a sibling of this one." >&2
	exit 1
fi

echo "==> Reading the server address from $INFRA_DIR"
HOST="$(terraform -chdir="$INFRA_DIR" output -raw ipv4)"
USER_NAME="$(terraform -chdir="$INFRA_DIR" output -raw admin_user)"
TARGET="$USER_NAME@$HOST"
echo "    $TARGET"

# Fail before touching anything, rather than halfway through.
echo "==> Checking the server is ready"
if ! ssh "$TARGET" "test -f $REMOTE_DIR/.env"; then
	echo "error: $REMOTE_DIR/.env is missing on the server. See step 2 in this script's header." >&2
	exit 1
fi
if ! ssh "$TARGET" "test -d /var/lib/classics"; then
	echo "error: /var/lib/classics is missing on the server. See step 1 in this script's header." >&2
	exit 1
fi

echo "==> Uploading source"
# Source only, and built on the far side: this uploads a couple of hundred
# kilobytes of Go instead of pushing a 15 MB image up a domestic uplink.
# --delete keeps the server's copy honest; the excludes are what must survive it.
rsync -az --delete \
	--exclude '.git' \
	--exclude '.env' \
	--exclude '*.db' \
	--exclude '*.db-shm' \
	--exclude '*.db-wal' \
	--exclude '.DS_Store' \
	--exclude '/classics' \
	./ "$TARGET:$REMOTE_DIR/"

echo "==> Building and restarting"
# --build because the image is built here; note that compose does NOT recreate a
# container when only .env changed, so use --force-recreate after editing it.
ssh "$TARGET" "cd $REMOTE_DIR && docker compose up -d --build"

echo "==> Verifying from inside the server"
# Loopback first. A failure here is unambiguously the application, with TLS,
# DNS and Caddy all taken out of the picture.
ssh "$TARGET" "curl -fsS --retry 5 --retry-connrefused --retry-delay 1 http://127.0.0.1:$PORT/healthz" >/dev/null
echo "    /healthz ok on 127.0.0.1:$PORT"

echo "==> Verifying from outside"
curl -fsS --retry 3 --retry-delay 2 "$URL/healthz" >/dev/null
echo "    $URL ok"

echo "==> Done"
