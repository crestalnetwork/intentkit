FROM ghcr.io/gohugoio/hugo:latest@sha256:aa7978ae2fee64f9280de889c9a74ad79681e048c0ffdd0f55980375b4588275 AS builder

USER root
RUN apk add --no-cache git

WORKDIR /src

COPY go.mod go.sum hugo.yaml ./
RUN hugo mod graph && hugo mod verify
COPY assets ./assets
COPY content ./content
COPY static ./static
RUN --network=none hugo --minify --panicOnWarning \
    && test -s public/advanced/architecture/index.html \
    && test -s public/advanced/architecture/agent.webp \
    && test -s public/licenses/flexsearch.txt \
    && grep -q '/vendor/flexsearch\.bundle\.min\.' public/index.html \
    && grep -q 'FlexSearch.js v0.8.143' public/vendor/flexsearch.bundle.min.*.js \
    && test -s public/advanced/tracing/index.html

FROM caddy:2-alpine@sha256:77c07d5ebfa5be9fd6c820d2094ae662c9e7eeb9bf98346b7f639900263ee2a2 AS runner

WORKDIR /srv
COPY --from=builder /src/public /srv

EXPOSE 80
CMD ["caddy", "file-server", "--root", "/srv", "--listen", ":80"]
