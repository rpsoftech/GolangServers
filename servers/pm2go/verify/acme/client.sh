#!/bin/sh
# Runs in a client container on the compose network. $1 = step.
apk add --no-cache curl openssl >/dev/null 2>&1
curl -s --cacert /minica.pem https://pebble:15000/roots/0 -o /root.pem || exit 9
case $1 in
  health) curl -sS --max-time 20 --cacert /root.pem -o /dev/null -w '%{http_code}' https://hub.test/healthz ;;
  redirect) curl -sS --max-time 10 -o /dev/null -w '%{http_code} %{redirect_url}' http://hub.test/healthz ;;
  issuer) echo | openssl s_client -connect hub.test:443 -servername hub.test 2>/dev/null | openssl x509 -noout -issuer -enddate -ext subjectAltName ;;
  wrongname) echo | openssl s_client -connect hub.test:443 -servername other.test 2>&1 | grep -c "alert\|handshake failure" ;;
esac
