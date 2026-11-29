FROM golang:1.26-alpine AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /src
COPY . .
RUN go get google.golang.org/genproto@latest \
    && go mod tidy \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
       go build -trimpath -ldflags="-s -w" -o /out/ts-guardian ./cmd/ts-guardian

FROM alpine:3.24
RUN apk add --no-cache ca-certificates wget \
    && mkdir -p /data/state

COPY --from=builder /out/ts-guardian /usr/local/bin/ts-guardian

LABEL org.opencontainers.image.source="https://github.com/boystyle2010/ts-guardian"
LABEL org.opencontainers.image.description="High-availability, fault-isolated Docker proxy with Tailscale tsnet, Cloudflare Tunnel/Access sync, WhoIs SSO, and auto-sleep"

EXPOSE 8081
VOLUME ["/data/state"]

HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/ts-guardian"]
