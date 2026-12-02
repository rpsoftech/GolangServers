# pm2go hub (web dashboard + API). Build from the repository root:
#   docker build -f servers/pm2go/deploy/Dockerfile -t pm2go-hub .
# Base images are pinned by digest; Dependabot (docker ecosystem) refreshes them
# by pull request. The tag stays for readability, the digest is what is used.
FROM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY servers/pm2go ./servers/pm2go
COPY utility/updater ./utility/updater
COPY utility/ops ./utility/ops
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags "-s -w -X github.com/rpsoftech/golang-servers/servers/pm2go/cli.Version=${VERSION}" \
    -o /out/pm2go ./servers/pm2go

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk add --no-cache ca-certificates tzdata wget \
 && addgroup -S pm2go && adduser -S -G pm2go -h /data pm2go \
 && mkdir -p /data && chown pm2go:pm2go /data
COPY --from=build /out/pm2go /usr/local/bin/pm2go
USER pm2go
# PMGO_TRUST_PROXY_ACK: the image listens on all interfaces inside the container network; the compose files publish the port on 127.0.0.1 only and Caddy is the only client.
ENV PMGO_HUB_HOME=/data PMGO_TRUST_PROXY=1 PMGO_TRUST_PROXY_ACK=1
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s \
  CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["pm2go", "hub"]
CMD ["--listen", ":8080"]
