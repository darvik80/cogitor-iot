# syntax=docker/dockerfile:1
# The toolchain stages run on the build host's own architecture. Their work is
# architecture-independent — an npm bundle is the same bytes either way, and Go
# cross-compiles with GOARCH — so without these pins buildx emulated node, vite
# and a full Go build for every target platform (16 min of emulated vite and a
# Go compile that ran over half an hour, versus 3.5 min native).
#
# The ARG default is what makes the file buildable with the legacy builder
# (DOCKER_BUILDKIT=0), which does not define BUILDPLATFORM and would otherwise
# fail on "FROM --platform=". BuildKit overrides it, so multi-arch builds still
# pick the real host platform. A single-arch host build should not inherit this
# default blindly: deploy.yml passes the daemon's own platform, and arm64 images
# come from the buildx runner, not from here.
ARG BUILDPLATFORM=linux/amd64
FROM --platform=$BUILDPLATFORM node:26-bookworm AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build
ARG VERSION=dev
ARG COMMIT=unknown
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
# Same fallback story as BUILDPLATFORM: under the legacy builder TARGETARCH is
# undefined, and guessing amd64 there would drop an amd64 binary into an arm64
# image. The host's own architecture is the only safe answer when it is missing.
RUN test -f internal/webui/dist/index.html \
 && CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH:-$(dpkg --print-architecture)} go build -ldflags="-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT}" -o /out/cogitor-iot ./cmd/cogitor-iot

FROM alpine:3.24
# /bin/sh is busybox ash: no brace expansion, list directories explicitly.
# Same identity and layout as the .deb: fixed uid/gid, no home directory,
# root-owned /opt/cogitor-iot and service-owned state under /var/opt/cogitor-iot.
RUN apk add --no-cache ca-certificates tzdata su-exec \
  && addgroup -S -g 1000 cogitor-iot \
  && adduser -S -D -H -u 1000 -G cogitor-iot -h /nonexistent -s /sbin/nologin cogitor-iot \
  && install -d -m 0755 -o root -g root /opt/cogitor-iot/bin /var/opt/cogitor-iot \
  && install -d -m 0700 -o cogitor-iot -g cogitor-iot /var/opt/cogitor-iot/lib /var/opt/cogitor-iot/etc \
  && install -d -m 2750 -o root -g cogitor-iot /var/opt/cogitor-iot/log
ENV PATH=/opt/cogitor-iot/bin:$PATH
WORKDIR /opt/cogitor-iot
COPY --from=build /out/cogitor-iot /opt/cogitor-iot/bin/cogitor-iot
COPY docker-entrypoint.sh /docker-entrypoint.sh
# Strip CR in case the build context comes from a Windows checkout (core.autocrlf).
RUN sed -i 's/\r$//' /docker-entrypoint.sh && chmod +x /docker-entrypoint.sh

# Container-side listeners. Remap on the host with -p HOST:CONTAINER and announce
# the host ports to clients with PUBLIC_BASE_URL / MQTT_*_PUBLIC_PORT.
ENV HTTP_ADDR=:8080 \
    METRICS_ADDR=:9102 \
    MQTT_ADDR=:1883 \
    MQTT_WS_ADDR=:8083 \
    MQTT_TLS_ADDR=:8883 \
    SQLITE_PATH=/var/opt/cogitor-iot/lib/platform.db
EXPOSE 8080 9102 1883 8083 8883

# lib: SQLite database + firmware; etc: config.yml written by the setup wizard + certs.
VOLUME ["/var/opt/cogitor-iot/lib", "/var/opt/cogitor-iot/etc"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD wget -qO- "http://127.0.0.1:${HTTP_ADDR##*:}/healthz" >/dev/null || exit 1

ENTRYPOINT ["/docker-entrypoint.sh"]
CMD ["/opt/cogitor-iot/bin/cogitor-iot"]
