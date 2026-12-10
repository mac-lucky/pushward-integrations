ARG GO_VERSION=1.27.5

FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src

# Copy module files for layer caching
COPY shared/go.mod shared/go.sum ./shared/
COPY backrest/go.mod backrest/go.sum ./backrest/
RUN cd backrest && go mod download

# Copy source
COPY shared/ ./shared/
COPY backrest/ ./backrest/
RUN cd backrest && CGO_ENABLED=0 go build -ldflags="-s -w" -o /pushward-backrest ./cmd/pushward-backrest

# The binary is static: the base only brings CA certificates and time zones.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.title="pushward-backrest" \
      org.opencontainers.image.description="Backrest backup progress Live Activity bridge for PushWard" \
      org.opencontainers.image.source="https://github.com/mac-lucky/pushward-integrations"

COPY --from=builder /pushward-backrest /pushward-backrest

ENV PUSHWARD_URL="https://api.pushward.app"

USER 1000:1000

ENTRYPOINT ["/pushward-backrest"]
CMD ["-config", "/config/config.yml"]
