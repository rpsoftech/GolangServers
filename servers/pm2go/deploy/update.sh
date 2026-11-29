#!/bin/sh
# Update the pm2go hub container: pull the image of the configured channel and,
# when it changed, back up, restart the hub only, verify /healthz and roll back
# on failure. Settings are the compose .env next to this file (PM2GO_IMAGE_TAG,
# OPSKIT_*). The logic lives in ops-kit/deploy/update.sh; this file only sets
# the pm2go defaults.
#
#   ./update.sh [--dry-run] [--force] [--channel staging|production|<version>] [-v]
#
# A deployment without a repository checkout copies ops-kit/deploy/update.sh
# next to this file as ops-kit-update.sh (or sets OPSKIT_UPDATE_SH).
set -eu

DIR=$(cd "$(dirname "$0")" && pwd)

if [ -n "${OPSKIT_UPDATE_SH:-}" ]; then
	ENGINE=$OPSKIT_UPDATE_SH
elif [ -f "$DIR/ops-kit-update.sh" ]; then
	ENGINE=$DIR/ops-kit-update.sh
elif [ -f "$DIR/../../../ops-kit/deploy/update.sh" ]; then
	ENGINE=$DIR/../../../ops-kit/deploy/update.sh
else
	echo "update.sh: ops-kit/deploy/update.sh not found; copy it next to this file as ops-kit-update.sh" >&2
	exit 1
fi

# default VAR VALUE: set VAR unless the environment or the .env file already does.
default() {
	eval "[ -z \"\${$1+x}\" ]" || return 0
	if [ -f "$DIR/.env" ] && grep -q "^$1=" "$DIR/.env"; then return 0; fi
	export "$1=$2"
}

default OPSKIT_COMPOSE_DIR "$DIR"
default OPSKIT_COMPOSE_FILES "docker-compose.yml docker-compose.hardened.yml"
default OPSKIT_SERVICE hub
default OPSKIT_IMAGE_REPO ghcr.io/rpsoftech/pm2go-hub
default OPSKIT_IMAGE_VAR PM2GO_IMAGE
default OPSKIT_TAG_VAR PM2GO_IMAGE_TAG
default OPSKIT_TAG_DEFAULT production
default OPSKIT_HEALTH_URL http://127.0.0.1:8080/healthz
default OPSKIT_HEALTH_EXPECT ok

exec sh "$ENGINE" "$@"
