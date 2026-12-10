ARG GO_VERSION=1.27.5

FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src

# Copy module files for layer caching
COPY shared/go.mod shared/go.sum ./shared/
COPY relay/go.mod relay/go.sum ./relay/
RUN cd relay && go mod download

# Copy source
COPY shared/ ./shared/
COPY relay/ ./relay/
RUN cd relay && CGO_ENABLED=0 go build -ldflags="-s -w" -o /pushward-relay ./cmd/pushward-relay

# The binary is static: the base only brings CA certificates and time zones.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.title="pushward-relay" \
      org.opencontainers.image.description="Multi-tenant webhook gateway for PushWard Live Activities" \
      org.opencontainers.image.source="https://github.com/mac-lucky/pushward-integrations"

COPY --from=builder /pushward-relay /pushward-relay

USER 1000:1000

EXPOSE 8090 9090

ENTRYPOINT ["/pushward-relay"]
CMD ["-config", "/config/config.yml"]
