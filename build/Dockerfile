FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGET
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/app ./cmd/$TARGET

# aws_signing_helper (IAM Roles Anywhere) is a glibc binary (libc + libresolv), so it is fetched and
# checked on debian, not alpine/musl.
FROM --platform=$TARGETPLATFORM debian:12-slim AS aws-tools
ARG TARGETARCH
ARG SIGNING_HELPER_VERSION=1.8.4
RUN apt-get update && apt-get install -y --no-install-recommends curl ca-certificates && \
    case "$TARGETARCH" in \
      amd64) ARCH="X86_64" ;; \
      arm64) ARCH="Aarch64" ;; \
      *)     echo "Unsupported arch: $TARGETARCH" && exit 1 ;; \
    esac && \
    curl -fLo /aws_signing_helper \
      "https://rolesanywhere.amazonaws.com/releases/${SIGNING_HELPER_VERSION}/${ARCH}/Linux/Amzn2023/aws_signing_helper" && \
    chmod +x /aws_signing_helper && \
    /aws_signing_helper version

# The worker's base differs from mcp-server's: the signing helper needs glibc, which
# distroless/static lacks. base-debian12 has glibc and still no shell (the worker execs the helper directly).
FROM gcr.io/distroless/base-debian12:nonroot AS worker
COPY --from=aws-tools /aws_signing_helper /usr/local/bin/aws_signing_helper
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]

# The agent embeds its migrations, prompts and replay cases (go:embed), so it carries no files beyond the helper.
FROM gcr.io/distroless/base-debian12:nonroot AS agent
COPY --from=aws-tools /aws_signing_helper /usr/local/bin/aws_signing_helper
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]

FROM gcr.io/distroless/static-debian12:nonroot AS mcp-server
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]
