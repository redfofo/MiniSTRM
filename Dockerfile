FROM node:24-alpine AS web-builder

WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json* ./
RUN npm install --no-audit --no-fund
COPY frontend/ ./
RUN npm run build

FROM golang:1.24-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ministrm ./cmd/ministrm

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && mkdir -p /config /media /watch /app/static

COPY --from=builder /out/ministrm /usr/local/bin/ministrm
COPY --from=web-builder /src/static/react-app /app/static/react-app

ENV CONFIG_DIR=/config \
    LOG_DIR=/config/logs \
    STRM_DIR=/media \
    STATIC_DIR=/app/static \
    HOST=0.0.0.0 \
    PORT=3005 \
    EMBY_PROXY_PORT=8090

EXPOSE 3005 8090
ENTRYPOINT ["/usr/local/bin/ministrm"]
