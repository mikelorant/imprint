FROM --platform=$BUILDPLATFORM golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

RUN CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
    go build -tags webengine_nonet -trimpath -ldflags="-s -w" \
    -o /out/imprint ./cmd/imprint

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -g 65532 -S imprint \
    && adduser -u 65532 -S -G imprint -h /home/imprint -s /sbin/nologin imprint \
    && mkdir -p /var/lib/imprint/state \
    && chown 65532:65532 /var/lib/imprint/state \
    && chmod 0700 /var/lib/imprint/state

COPY --from=build /out/imprint /usr/local/bin/imprint

ENV XDG_STATE_HOME=/var/lib/imprint/state

USER 65532:65532
WORKDIR /

ENTRYPOINT ["/usr/local/bin/imprint"]
