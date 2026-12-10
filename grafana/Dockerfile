ARG GO_VERSION=1.27.5

FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src

# Copy module files for layer caching
COPY shared/go.mod shared/go.sum ./shared/
COPY grafana/go.mod grafana/go.sum ./grafana/
RUN cd grafana && go mod download

# Copy source
COPY shared/ ./shared/
COPY grafana/ ./grafana/
RUN cd grafana && CGO_ENABLED=0 go build -ldflags="-s -w" -o /pushward-grafana ./cmd/pushward-grafana

# The binary is static: the base only brings CA certificates and time zones.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.title="pushward-grafana" \
      org.opencontainers.image.description="Grafana alert timeline bridge for PushWard" \
      org.opencontainers.image.source="https://github.com/mac-lucky/pushward-integrations"

COPY --from=builder /pushward-grafana /pushward-grafana

USER 1000:1000

EXPOSE 8090

ENTRYPOINT ["/pushward-grafana"]
CMD ["-config", "/config/config.yml"]
