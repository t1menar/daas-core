# syntax=docker/dockerfile:1

# Сборка на платформе билдера, бинарь под TARGETARCH, CGO выключен.
FROM --platform=$BUILDPLATFORM golang:1.23.12-alpine3.21 AS build
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
ARG TARGETOS
ARG TARGETARCH
RUN GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-$(go env GOARCH)}" go build -trimpath -o /out/core ./cmd/core

FROM alpine:3.20
RUN addgroup -S -g 10001 daas \
    && adduser -S -D -H -u 10001 -G daas daas
COPY --from=build /out/core /usr/local/bin/core
USER daas
EXPOSE 8080
ENV DAAS_CORE_HTTP_ADDR=:8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/core"]
