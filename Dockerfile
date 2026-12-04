# Stage 1: Build (chạy trực tiếp trên CPU thật của máy build, cross-compile nhanh cho cả amd64 & arm64)
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

WORKDIR /src

COPY . .

ARG TARGETOS=linux
ARG TARGETARCH

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go get google.golang.org/genproto@latest && \
    go mod tidy && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/ts-guardian ./cmd/ts-guardian

# Stage 2: Runtime gọn nhẹ (đóng gói đúng kiến trúc đích)
FROM alpine:3.25@sha256:c0842bd71f735671dfed8716632d34c9774e108e836aaae37b7109f30ad238e1

RUN apk add --no-cache ca-certificates tzdata \
    && mkdir -p /data/state

COPY --from=builder /out/ts-guardian /usr/local/bin/ts-guardian

ENV STATE_DIR=/data/state \
    DASHBOARD_ADDR=:8081

EXPOSE 8081

HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/usr/local/bin/ts-guardian"]
