FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X github.com/withzu/kura/internal/kura.Version=${VERSION}" \
    -o /kura ./cmd/kura

FROM alpine:3.22
LABEL org.opencontainers.image.vendor="The Zu Company" org.opencontainers.image.url="https://thezucompany.com" org.opencontainers.image.licenses="MIT" org.opencontainers.image.description="Scheduled Git repository backups to S3"
RUN apk add --no-cache git openssh-client ca-certificates \
 && adduser -D -H -u 10001 kura \
 && mkdir -p /cache \
 && chown kura:kura /cache
COPY --from=build /kura /usr/local/bin/kura
USER kura
ENV HOME=/tmp
ENTRYPOINT ["/usr/local/bin/kura"]
