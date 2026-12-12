# Build context: this directory (server/).

# WeChat voice messages are SILK v3; the channel transcodes them with this
# decoder and lame. Pinned to a reviewed commit.
FROM alpine:3.22 AS silk
RUN apk add --no-cache git build-base
RUN git clone https://github.com/kn007/silk-v3-decoder.git /src \
    && cd /src && git checkout 507be6bca8ce1fb977a061481f1d79e8c610e309 \
    && cd silk && make

FROM debian:trixie-slim AS fonts
RUN apt-get update && apt-get install -y --no-install-recommends fonts-arphic-gbsn00lp \
    && cp "$(find /usr/share/fonts -iname gbsn00lp.ttf -print -quit)" /post.ttf

FROM golang:1.27 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG RELEASE=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/intentkit ./cmd/intentkit

FROM alpine:3.22
RUN apk add --no-cache ca-certificates lame && adduser -D -H -u 65532 nonroot
COPY --from=fonts /post.ttf /usr/local/share/fonts/post.ttf
COPY --from=fonts /usr/share/doc/fonts-arphic-gbsn00lp/copyright /usr/local/share/fonts/copyright
COPY --from=silk /src/silk/decoder /usr/local/bin/silk_v3_decoder
COPY --from=builder /out/intentkit /intentkit
ARG RELEASE=dev
ENV RELEASE=${RELEASE}
USER 65532:65532
EXPOSE 8000
ENTRYPOINT ["/intentkit"]
