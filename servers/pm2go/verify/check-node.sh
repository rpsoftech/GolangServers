#!/usr/bin/env bash
# Runs inside the Linux test node (node.Dockerfile). Exit code is the number of
# failed checks. Environment: PEER_URL (http url of a 64 MiB file, optional).
export PMGO_HOME=/tmp/pmgo
mkdir -p "$PMGO_HOME" /data
FAIL=0
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; FAIL=$((FAIL + 1)); }
info() { echo "INFO $*"; }
# check NAME COMMAND...: runs the command, reports pass or fail
check() { local n=$1; shift; if "$@"; then pass "$n"; else fail "$n"; fi; }
within() { awk -v v="$1" -v lo="$2" -v hi="$3" 'BEGIN{exit !(v>=lo && v<=hi)}'; }
wait_for() { local t=$1; shift; for _ in $(seq 1 $((t * 5))); do "$@" && return 0; sleep 0.2; done; return 1; }

start_daemon() {
  (pm2go daemon --metrics-listen 127.0.0.1:9110 >>/tmp/daemon.log 2>&1 &)
  wait_for 10 pm2go ping >/dev/null 2>&1
}
daemon_pid() { pgrep -f 'pm2go daemon' | head -1; }
status_of() { pm2go jlist | jq -r --arg n "$1" '[.[]|select(.name==$n)][0].status' 2>/dev/null; }
pid_of() { pm2go jlist | jq -r --arg n "$1" '[.[]|select(.name==$n)][0].pid' 2>/dev/null; }
pids_of() { pm2go jlist | jq -r --arg n "$1" '.[]|select(.name==$n)|.pid' 2>/dev/null; }
count_online() { pm2go jlist | jq --arg n "$1" '[.[]|select(.name==$n and .status=="online")]|length' 2>/dev/null; }
metric() { curl -s 127.0.0.1:9110/metrics | grep -E "^$1" | head -1 | awk '{print $2}'; }
get() { curl -s --max-time 2 "127.0.0.1:$1/"; }
is_online() { [ "$(status_of "$1")" = online ]; }
two_online() { [ "$(count_online web)" = 2 ]; }

start_daemon || { fail "daemon starts"; exit 1; }
pass "daemon starts"

echo "== 1. shared socket and wait_ready (#98)"
pm2go start /usr/local/bin/app --name web --instances 2 --listen :8101 --wait-ready >/dev/null
check "2 instances online" wait_for 15 two_online
declare -A seen=()
for _ in $(seq 1 60); do p=$(get 8101 | cut -d" " -f1); [ -n "$p" ] && seen[$p]=1; done
info "answering pids over 60 requests: ${!seen[*]} (the kernel need not balance accepts)"
ino=$(for p in $(pids_of web); do readlink "/proc/$p/fd/3"; done | sort -u)
check "both instances hold the same listening socket as fd 3 ($ino)" test "$(echo "$ino" | wc -l)" = 1 -a -n "$ino"
check "at least one instance answers" test "${#seen[@]}" -ge 1
# zero failed requests during a reload
(
  bad=0
  for _ in $(seq 1 150); do get 8101 >/dev/null || bad=$((bad + 1)); sleep 0.05; done
  echo $bad >/tmp/bad
) &
pm2go reload web >/dev/null 2>&1
wait
check "reload drops no request (failed: $(cat /tmp/bad))" test "$(cat /tmp/bad)" = 0
pm2go delete web >/dev/null 2>&1

pm2go start /usr/local/bin/app --name slow --listen :8102 --wait-ready --listen-timeout 15000 -- -ready-delay 3s >/dev/null
sleep 1
check "wait_ready: launching before the ready line" test "$(status_of slow)" = launching
check "wait_ready: socket accepts while launching" test -n "$(get 8102)"
check "wait_ready: online after the ready line" wait_for 10 is_online slow
pm2go delete slow >/dev/null 2>&1

pm2go start /usr/local/bin/app --name mute --listen :8103 --wait-ready --listen-timeout 2000 --no-autorestart -- -never-ready >/dev/null
sleep 5
check "wait_ready: app that never signals does not become online (status: $(status_of mute))" test "$(status_of mute)" != online
pm2go delete mute >/dev/null 2>&1

echo "== 2. /proc numbers against a known load"
NCPU=$(nproc)
pm2go start /usr/local/bin/app --name burn -- -burn >/dev/null
pm2go start /usr/local/bin/app --name mem -- -mem-mb 100 >/dev/null
sleep 8
cpu=$(metric 'pm2go_process_cpu_percent\{process="burn"')
rss=$(metric 'pm2go_process_memory_bytes\{process="mem"')
check "process cpu of a one-core busy loop is 70..130 (got $cpu)" within "${cpu:-0}" 70 130
check "process memory of 100 MiB held is 100..140 MiB (got $rss B)" within "$(awk -v v="${rss:-0}" 'BEGIN{print v/1048576}')" 100 140
pm2go delete burn >/dev/null 2>&1
pm2go delete mem >/dev/null 2>&1
sleep 6
W=$((NCPU / 2))
[ "$W" -lt 1 ] && W=1
stress-ng --cpu "$W" --timeout 20s >/dev/null 2>&1 &
sleep 12
hcpu=$(metric pm2go_host_cpu_percent)
wait
want=$(awk -v w=$W -v n="$NCPU" 'BEGIN{print 100*w/n}')
info "host cpu loaded=$hcpu expected about $want ($W of $NCPU cpus)"
check "host cpu within 15 points of the load" within "${hcpu:-0}" "$(awk -v w="$want" 'BEGIN{print w-15}')" "$(awk -v w="$want" 'BEGIN{print w+15}')"
m0=$(metric pm2go_host_memory_used_bytes)
stress-ng --vm 1 --vm-bytes 512M --vm-keep --timeout 12s >/dev/null 2>&1 &
sleep 8
m1=$(metric pm2go_host_memory_used_bytes)
wait
dm=$(awk -v a="$m1" -v b="$m0" 'BEGIN{print (a-b)/1048576}')
check "host memory grows by about 512 MiB under stress (delta $dm MiB)" within "$dm" 400 700
d0=$(metric pm2go_host_disk_used_bytes)
dd if=/dev/zero of=/data/big bs=1M count=300 conv=fsync 2>/dev/null
sleep 6
d1=$(metric pm2go_host_disk_used_bytes)
dd_=$(awk -v a="$d1" -v b="$d0" 'BEGIN{print (a-b)/1048576}')
check "host disk used grows by about 300 MiB after a 300 MiB write (delta $dd_ MiB)" within "$dd_" 250 400
rm -f /data/big
if [ -n "$PEER_URL" ]; then
  curl -s --limit-rate 8M "$PEER_URL" -o /dev/null || info "download failed"&
  sleep 6
  curl -s 127.0.0.1:9110/metrics | grep host_net_receive >&2
  rx=$(curl -s 127.0.0.1:9110/metrics | grep -E '^pm2go_host_net_receive_bytes_per_second\{interface="eth0"' | awk '{print $2}')
  wait
  check "network receive rate of an 8 MB/s download is 5..11 MB/s (got $rx B/s)" within "$(awk -v v="${rx:-0}" 'BEGIN{print v/1e6}')" 5 11
else
  info "network check skipped: no PEER_URL"
fi

echo "== 4. daemon restart keeps processes (#99)"
pm2go start /usr/local/bin/app --name keep --listen :8104 >/dev/null
wait_for 10 is_online keep
p0=$(pid_of keep)
a0=$(get 8104)
kill -TERM "$(daemon_pid)"
sleep 2
check "child alive after daemon SIGTERM" kill -0 "$p0"
check "port still answers with the daemon down" test "$(get 8104)" = "$a0"
start_daemon
sleep 3
check "same pid adopted after restart (pid $p0)" test "$(pid_of keep)" = "$p0"
check "adopted app online" is_online keep
kill -KILL "$(daemon_pid)"
sleep 1
check "child alive after daemon SIGKILL" kill -0 "$p0"
start_daemon
sleep 3
check "same pid adopted after SIGKILL" test "$(pid_of keep)" = "$p0"
pm2go restart keep >/dev/null 2>&1
sleep 3
p1=$(pid_of keep)
check "restart after adoption: new pid, same port answers" test "$p1" != "$p0" -a -n "$(get 8104)"
pm2go kill >/dev/null 2>&1
sleep 1

echo "RESULT failed=$FAIL"
exit $FAIL
