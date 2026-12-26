# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev

WORKDIR /src

# Download dependencies before copying the source so normal rebuilds can use
# the module cache.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN mkdir -p /data \
    && touch /data/.keep \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
       go build -trimpath -ldflags="-X github.com/layou233/zbproxy/v3/version.CommitHash=${VERSION} -s -w -buildid=" \
       -o /out/zbproxy ./cmd/zbproxy

FROM debian:bookworm-slim
# TCP path diagnostics use the packaged mtr-packet helper.
RUN apt-get update && apt-get install -y --no-install-recommends mtr-tiny ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /data
COPY --from=build /out/zbproxy /usr/local/bin/zbproxy
COPY --from=build /data/.keep /data/.keep

VOLUME ["/data"]
EXPOSE 25560
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/zbproxy"]
