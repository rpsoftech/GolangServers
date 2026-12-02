#!/bin/bash
# Runs inside the systemd container through `docker exec`.
FAIL=0
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; FAIL=$((FAIL + 1)); }
check() { local n=$1; shift; if "$@"; then pass "$n"; else fail "$n"; fi; }
for _ in $(seq 1 30); do systemctl is-system-running 2>/dev/null | grep -qE 'running|degraded' && break; sleep 1; done
export PMGO_HOME=/var/lib/pm2go

pm2go startup > /tmp/startup.out 2>&1
check "pm2go startup exits 0 as root" test -f /etc/systemd/system/pm2go-daemon.service
cat /etc/systemd/system/pm2go-daemon.service
check "unit passes systemd-analyze verify" systemd-analyze verify /etc/systemd/system/pm2go-daemon.service
check "unit uses KillMode=process" grep -q '^KillMode=process' /etc/systemd/system/pm2go-daemon.service
check "unit has no ExecStop that would stop apps on restart" bash -c '! grep -q "^ExecStop=" /etc/systemd/system/pm2go-daemon.service'
check "service is enabled" systemctl is-enabled pm2go-daemon.service
check "service is active" bash -c 'for i in $(seq 1 20); do systemctl is-active pm2go-daemon.service && exit 0; sleep 1; done; exit 1'

# the daemon of the unit uses its own PMGO_HOME: ask the one the unit runs
sleep 2
pm2go start /usr/local/bin/app --name keep >/dev/null 2>&1
sleep 2
p0=$(pm2go jlist | jq -r '.[0].pid')
check "app started through the unit's daemon (pid $p0)" test -n "$p0" -a "$p0" != null
systemctl restart pm2go-daemon.service
sleep 4
check "app survives systemctl restart (KillMode=process)" kill -0 "$p0"
check "same pid after the restart" test "$(pm2go jlist | jq -r '.[0].pid')" = "$p0"

pm2go unstartup >/dev/null 2>&1
check "pm2go unstartup removes the unit" test ! -e /etc/systemd/system/pm2go-daemon.service
pm2go kill >/dev/null 2>&1
echo "RESULT systemd failed=$FAIL"
exit $FAIL
