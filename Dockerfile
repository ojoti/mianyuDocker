# syntax=docker/dockerfile:1.7

ARG GO_VERSION=1.26

FROM golang:${GO_VERSION}-alpine AS build-base
WORKDIR /src

RUN apk add --no-cache ca-certificates git tzdata

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY api ./api

ARG TARGETOS=linux
ARG TARGETARCH

FROM build-base AS build-control-plane
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
    go build -trimpath -ldflags="-s -w" -o /out/control-plane ./cmd/control-plane

FROM build-base AS build-node-agent
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
    go build -trimpath -ldflags="-s -w" -o /out/node-agent ./cmd/node-agent

FROM alpine:3.22 AS runtime-base
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -g 65532 -S app \
    && adduser -u 65532 -S -D -H -G app app
WORKDIR /app

FROM runtime-base AS control-plane
RUN mkdir -p /var/lib/mianyu/certs \
    && chown 65532:65532 /var/lib/mianyu/certs \
    && chmod 700 /var/lib/mianyu/certs
COPY --from=build-control-plane /out/control-plane /app/control-plane
COPY migrations /app/migrations
COPY LICENSE /app/LICENSE
COPY internal/api/web/*license.txt internal/api/web/lucide.txt /app/licenses/
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app/control-plane"]

FROM node:22-alpine AS demo-agent
COPY --chmod=0444 scripts/demo-agent.cjs /demo.cjs
USER 65532:65532
ENTRYPOINT ["node", "/demo.cjs"]

FROM runtime-base AS node-agent
RUN apk add --no-cache aws-cli \
    && mkdir -p /var/lib/mianyu/backups \
    && chown 65532:65532 /var/lib/mianyu/backups \
    && chmod 700 /var/lib/mianyu/backups
COPY --from=build-node-agent /out/node-agent /app/node-agent
COPY LICENSE /app/LICENSE
USER 65532:65532
ENTRYPOINT ["/app/node-agent"]
