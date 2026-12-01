#!/usr/bin/env bash
# Checks the hub's Let's Encrypt path (--acme-domain) against Pebble.
set -u
cd "$(dirname "$0")" || exit 2
export MSYS_NO_PATHCONV=1
PEBBLE=ghcr.io/letsencrypt/pebble:2.7.0@sha256:c156cabea562e43ed0060bddc03539c07de40e311b52c6b0e5ea710a496e56b8
TMP=.tmp-run; rm -rf "$TMP"; mkdir -p "$TMP"
FAIL=0
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; FAIL=$((FAIL + 1)); }
dc() { PEBBLE_CA="./$TMP/minica.pem" docker compose -f compose.yml "$@"; }
cleanup() {
  dc down -v --remove-orphans >/dev/null 2>&1
  docker rm -f pm2go-verify-acme-client >/dev/null 2>&1
  rm -rf "$TMP"
}
trap cleanup EXIT

# Pebble's test CA signs the certificate of its own directory endpoint.
id=$(docker create "$PEBBLE") && docker cp "$id:/test/certs/pebble.minica.pem" "$TMP/minica.pem" && docker rm "$id" >/dev/null || exit 2

dc up -d >/dev/null 2>&1 || { fail "compose up"; dc logs; exit 1; }
client() { docker run --rm --network pm2go-verify-acme_acme -v "$PWD/$TMP/minica.pem:/minica.pem:ro" -v "$PWD/client.sh:/client.sh:ro" alpine:3.21 sh /client.sh "$1" 2>/dev/null; }
issued() { dc logs pebble 2>&1 | grep -c "Issued certificate"; }

code=""
for _ in $(seq 1 30); do
  code=$(client health)
  [ "$code" = 200 ] && break
  sleep 3
done
if [ "$code" = 200 ]; then pass "hub serves /healthz over TLS with a Pebble-issued certificate (HTTP-01 or TLS-ALPN-01 validated)"; else fail "no certificate issued (last code '$code')"; dc logs hub pebble 2>&1 | tail -30; fi
iss=$(client issuer)
echo "INFO $iss" | tr '\n' ' '; echo
case $iss in *Pebble*) pass "certificate issuer is the Pebble CA" ;; *) fail "unexpected issuer" ;; esac
case $iss in *hub.test*) pass "certificate is valid for hub.test" ;; *) fail "unexpected names" ;; esac
r=$(client redirect)
case $r in "308 https://hub.test"*) pass "plain HTTP on :80 redirects to HTTPS ($r)" ;; *) fail "redirect: '$r'" ;; esac
[ "$(client wrongname)" -ge 1 ] 2>/dev/null && pass "a name outside --acme-domain is refused (HostPolicy)" || fail "unlisted host name not refused"
n1=$(issued)
dc restart hub >/dev/null 2>&1
sleep 5
code=$(client health)
n2=$(issued)
if [ "$code" = 200 ] && [ "$n1" = "$n2" ]; then pass "after a hub restart the cached certificate is reused (issued: $n1 before, $n2 after)"; else fail "restart: code '$code', issued $n1 -> $n2"; fi
echo "RESULT acme failed=$FAIL"
exit $FAIL
