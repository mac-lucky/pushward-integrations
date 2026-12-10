ARG GO_VERSION=1.27.5

FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src

# Copy module files for layer caching
COPY shared/go.mod shared/go.sum ./shared/
COPY sabnzbd/go.mod sabnzbd/go.sum ./sabnzbd/
RUN cd sabnzbd && go mod download

# Copy source
COPY shared/ ./shared/
COPY sabnzbd/ ./sabnzbd/
RUN cd sabnzbd && CGO_ENABLED=0 go build -ldflags="-s -w" -o /pushward-sabnzbd ./cmd/pushward-sabnzbd

# The binary is static: the base only brings CA certificates and time zones.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.title="pushward-sabnzbd" \
      org.opencontainers.image.description="SABnzbd Live Activity bridge for PushWard" \
      org.opencontainers.image.source="https://github.com/mac-lucky/pushward-integrations"

COPY --from=builder /pushward-sabnzbd /pushward-sabnzbd

USER 1000:1000

EXPOSE 8090

ENTRYPOINT ["/pushward-sabnzbd"]
CMD ["-config", "/config/config.yml"]
