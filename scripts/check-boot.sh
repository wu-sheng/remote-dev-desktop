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

# The demo gateway is opt-in (make install-demo-gateway): a fresh host, or one built before
# demos, runs without it. Verify it only where its unit is installed, so this check still
# passes on hosts that serve no demos.
if systemctl --user cat demo-gateway.service >/dev/null 2>&1; then
    check_unit demo-gateway.service --user
    if command -v curl >/dev/null 2>&1; then
        if curl -fsS -o /dev/null --max-time 5 http://127.0.0.1:8091/healthz; then
            echo 'demo-gateway.service: /healthz ok'
        else
            echo 'demo-gateway.service is active but 127.0.0.1:8091/healthz did not answer' >&2
            exit 1
        fi
    fi
else
    echo 'demo-gateway.service: not installed (demo gateway is opt-in)'
fi
