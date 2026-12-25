# 在本机架构上交叉编译，所以在 u5b 上也能快速编出 Pi Zero 用的版本
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY app/ ./app/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags="-s -w" -o /host_panel ./app

FROM scratch

COPY --from=builder /host_panel /host_panel
# 检查更新要用 HTTPS 连 ghcr.io
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

EXPOSE 9180

HEALTHCHECK --interval=60s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/host_panel", "-healthcheck"]

CMD ["/host_panel"]
