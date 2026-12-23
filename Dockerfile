FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build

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

FROM alpine:3.25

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
