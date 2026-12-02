# Linux test node for the pm2go checks: pm2go and the test app are built on the
# host (see run.sh) and copied in; stress-ng supplies a known load.
FROM alpine:3.21
RUN apk add --no-cache bash curl jq stress-ng procps
COPY bin/pm2go bin/app /usr/local/bin/
COPY check-node.sh /check-node.sh
ENTRYPOINT ["bash", "/check-node.sh"]
