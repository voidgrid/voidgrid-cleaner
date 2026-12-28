# syntax=docker/dockerfile:1

# The disc converter: HandBrake (with Intel Quick Sync) and ffmpeg, driven by a
# small Go service. Its tests run with the main image's build, which gates a release.
FROM golang:1.27-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/voidgrid-converter ./cmd/voidgrid-converter

FROM jlesage/handbrake:v26.12.3
RUN apk add --no-cache ffmpeg
COPY --from=builder /out/voidgrid-converter /usr/local/bin/voidgrid-converter
USER 1000:1000
ENV HOME=/tmp \
    VGC_CONVERTER_LISTEN=0.0.0.0:8791
EXPOSE 8791
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8791/healthz || exit 1
# The base image's own entry point starts its desktop app; this replaces it.
ENTRYPOINT ["/usr/local/bin/voidgrid-converter"]
CMD []
