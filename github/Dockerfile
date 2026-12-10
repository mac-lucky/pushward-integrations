ARG GO_VERSION=1.27.5

FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src

# Copy module files for layer caching
COPY shared/go.mod shared/go.sum ./shared/
COPY github/go.mod github/go.sum ./github/
RUN cd github && go mod download

# Copy source
COPY shared/ ./shared/
COPY github/ ./github/
RUN cd github && CGO_ENABLED=0 go build -ldflags="-s -w" -o /pushward-github ./cmd/pushward-github

# The binary is static: the base only brings CA certificates and time zones.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.title="pushward-github" \
      org.opencontainers.image.description="GitHub Actions Live Activity bridge for PushWard" \
      org.opencontainers.image.source="https://github.com/mac-lucky/pushward-integrations"

COPY --from=builder /pushward-github /pushward-github

ENV PUSHWARD_URL="https://api.pushward.app"

USER 1000:1000

ENTRYPOINT ["/pushward-github"]
CMD ["-config", "/config/config.yml"]
