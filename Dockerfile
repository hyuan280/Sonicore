FROM node:22-alpine AS web-builder

RUN npm config set registry https://registry.npmmirror.com

WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM nginx:1.30.8-alpine3.24-slim@sha256:e9eaa7298465eab06d618c51556fdcf3fb5061f9ff40bd28ee898fbd7ee7f900 AS web

COPY deploy/nginx/sonicore.conf /etc/nginx/conf.d/default.conf
COPY --from=web-builder /web/dist/ /usr/share/nginx/html/
EXPOSE 2880 28880

FROM golang:1.26-alpine AS go-builder

ENV GOPROXY=https://mirrors.aliyun.com/goproxy/,direct

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o sonicore ./cmd/sonicore

FROM alpine:3.24 AS app

ARG ALPINE_MIRROR=https://dl-cdn.alpinelinux.org/alpine
RUN apk add --no-cache --repositories-file /dev/null \
    --repository "${ALPINE_MIRROR}/v3.24/main" \
    --repository "${ALPINE_MIRROR}/v3.24/community" \
    ca-certificates ffmpeg ffplay pulseaudio-utils tzdata

RUN addgroup -g 1000 sonicore && adduser -u 1000 -G sonicore -D -h /opt/sonicore sonicore

WORKDIR /opt/sonicore
RUN mkdir -p bin web music data/images data/cache && chown -R sonicore:sonicore /opt/sonicore

COPY --from=go-builder /build/sonicore bin/sonicore
COPY --from=web-builder /web/dist web/

ENV SONICORE_SERVER_HOST=0.0.0.0
ENV SONICORE_SERVER_WEB_DIR=/opt/sonicore/web
ENV SONICORE_DATA_MUSIC_DIR=/opt/sonicore/music
ENV SONICORE_DATA_DATA_DIR=/opt/sonicore/data
ENV SONICORE_DATA_IMAGES_DIR=/opt/sonicore/data/images
ENV SONICORE_DATA_CACHE_DIR=/opt/sonicore/data/cache

USER sonicore
EXPOSE 4530

ENTRYPOINT ["bin/sonicore"]
