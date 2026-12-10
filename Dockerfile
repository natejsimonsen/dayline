FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/natejsimonsen/dayline/internal/telemetry.Version=$VERSION" -o /out/dayline ./cmd/dayline && mkdir /out/data

# No shell, no packages, not root: just the binary, TLS certificates and /data.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/dayline /dayline
COPY --from=build --chown=65532:65532 /out/data /data
ENV DB_PATH=/data/dayline.db
VOLUME /data
EXPOSE 8090
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/dayline", "healthcheck"]
ENTRYPOINT ["/dayline"]
