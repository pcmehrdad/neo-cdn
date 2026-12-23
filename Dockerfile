# ---- Build stage ----
FROM golang:1.27-alpine AS builder

ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

RUN apk add --no-cache ca-certificates git && update-ca-certificates

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY main.go ./
COPY internal/ ./internal/

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w \
    -X github.com/pcmehrdad/neo-cdn/internal/version.Version=${VERSION} \
    -X github.com/pcmehrdad/neo-cdn/internal/version.Commit=${COMMIT} \
    -X github.com/pcmehrdad/neo-cdn/internal/version.BuildDate=${BUILD_DATE}" \
    -o /out/neo-cdn .

# ---- Runtime stage ----
FROM alpine:latest

LABEL maintainer="Mehrdad Amini" \
      description="NeoCDN — public multi-master CDN with S3 API" \
      org.opencontainers.image.source="https://github.com/pcmehrdad/neo-cdn"

RUN apk add --no-cache ca-certificates curl \
  && adduser -D -u 1000 -g 1000 app \
  && mkdir -p /app/data \
  && chown -R app:app /app

WORKDIR /app

COPY --from=builder /out/neo-cdn /app/neo-cdn
COPY configs/config.yaml /app/config.yaml

USER 1000:1000

EXPOSE 4101 4102 4103

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD curl -fsS http://localhost:4101/health || exit 1

ENTRYPOINT ["/app/neo-cdn"]
CMD ["--config", "/app/config.yaml"]
