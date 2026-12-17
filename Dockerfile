# bapsearch: one static binary, the web interface embedded (built from web/
# and committed in internal/ui/dist, so no Node here).
FROM alpine:3.22 AS stack-config
WORKDIR /config-source
COPY deploy/bootstrap/ ./
COPY deploy/authelia/configuration.yml ./authelia.yml
COPY contrib/searxng/settings.yml ./searxng.yml
ENTRYPOINT ["/bin/sh", "/config-source/prepare.sh"]

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/bapsearch ./cmd/bapsearch \
 && mkdir -p /out/data

# distroless/static: CA certificates and time zones, no shell, runs as
# nonroot (65532).
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/bapsearch /bapsearch
# A named volume mounted on /data starts with this directory's owner.
COPY --from=build --chown=65532:65532 /out/data /data
ENV BAPSEARCH_ADDR=:8080 \
    BAPSEARCH_DATA_DIR=/data \
    BAPSEARCH_CONFIG=/etc/bapsearch/bapsearch.toml
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=6s CMD ["/bapsearch", "health"]
ENTRYPOINT ["/bapsearch"]
CMD ["serve"]
