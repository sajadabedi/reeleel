# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${BUILD_DATE}" \
    -o /out/reeleel ./cmd/reeleel

FROM alpine:3.25

ARG VERSION=dev
ARG YTDLP_VERSION=2026.12.06
ARG YTDLP_SHA256=72dc239eb5d7706361f166198753981d5353ef2d44672d0a5034a57ce595b26d

LABEL org.opencontainers.image.title="Reeleel" \
      org.opencontainers.image.description="Lightweight self-hosted trailer downloader service for Jellyfin, Emby, Plex, and Silo" \
      org.opencontainers.image.url="https://github.com/sajadabedi/reeleel" \
      org.opencontainers.image.source="https://github.com/sajadabedi/reeleel" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}"

RUN apk add --no-cache ca-certificates tzdata ffmpeg python3 quickjs-ng && \
    apk add --no-cache --virtual .fetch-deps curl && \
    curl -fsSL "https://github.com/yt-dlp/yt-dlp/releases/download/${YTDLP_VERSION}/yt-dlp" -o /usr/local/bin/yt-dlp && \
    echo "${YTDLP_SHA256}  /usr/local/bin/yt-dlp" | sha256sum -c - && \
    chmod 0755 /usr/local/bin/yt-dlp && \
    apk del .fetch-deps && \
    addgroup -g 1000 -S reeleel && \
    adduser -D -S -u 1000 -G reeleel -h /config reeleel && \
    mkdir -p /config /data && \
    chown -R 1000:1000 /config /data

COPY --from=builder /out/reeleel /usr/local/bin/reeleel

USER 1000:1000
WORKDIR /config

ENV HOME=/config \
    MEDIA_PATH=/data \
    CONFIG_PATH=/config \
    LISTEN_ADDR=:7890 \
    YTDLP_JS_RUNTIMES=quickjs \
    TZ=UTC

EXPOSE 7890

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["/usr/local/bin/reeleel", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/reeleel"]
CMD ["serve"]
