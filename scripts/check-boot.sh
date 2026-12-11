#!/bin/sh
# Read-only startup audit for the remotedev.ws VM; run as the workstation user.
set -eu

check_unit() {
    unit=$1
    shift
    for state in enabled active; do
        if ! systemctl "$@" "is-$state" --quiet "$unit"; then
            echo "$unit is not $state" >&2
            return 1
        fi
    done
    echo "$unit: enabled and active"
}

if [ "$(loginctl show-user "$(id -un)" -p Linger --value)" != yes ]; then
    echo "User lingering is disabled; the workstation's user services need it at boot." >&2
    exit 1
fi
echo 'User lingering: enabled'
check_unit aoe-dashboard.service --user
check_unit desktop-server.service --user
check_unit haproxy.service
check_unit aoe-sync-web-token.path
check_unit snap.certbot.renew.timer
