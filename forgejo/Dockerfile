ARG GO_VERSION=1.27.5

FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src

# Copy module files for layer caching
COPY shared/go.mod shared/go.sum ./shared/
COPY forgejo/go.mod forgejo/go.sum ./forgejo/
RUN cd forgejo && go mod download

# Copy source
COPY shared/ ./shared/
COPY forgejo/ ./forgejo/
RUN cd forgejo && CGO_ENABLED=0 go build -ldflags="-s -w" -o /pushward-forgejo ./cmd/pushward-forgejo

# The binary is static: the base only brings CA certificates and time zones.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.title="pushward-forgejo" \
      org.opencontainers.image.description="Forgejo Actions Live Activity bridge for PushWard" \
      org.opencontainers.image.source="https://github.com/mac-lucky/pushward-integrations"

COPY --from=builder /pushward-forgejo /pushward-forgejo

ENV PUSHWARD_URL="https://api.pushward.app"

USER 1000:1000

ENTRYPOINT ["/pushward-forgejo"]
CMD ["-config", "/config/config.yml"]
