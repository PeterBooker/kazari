# syntax=docker/dockerfile:1
# check=error=true
# Dependabot refreshes the digests; the maintenance skill moves the tags.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
WORKDIR /src
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
RUN --mount=type=bind,target=. \
    --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X github.com/PeterBooker/kazari/internal/buildinfo.version=${VERSION} -X github.com/PeterBooker/kazari/internal/buildinfo.commit=${COMMIT} -X github.com/PeterBooker/kazari/internal/buildinfo.date=${DATE}" \
    -o /out/kazari ./cmd/kazari
RUN mkdir /out/data

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/kazari /usr/local/bin/kazari
# A new named volume copies this directory's owner, so the server can write to it.
COPY --from=build --chown=65532:65532 /out/data /var/lib/kazari
# The base sets it too; stated so that another base tag cannot run as root.
USER 65532:65532
VOLUME /var/lib/kazari
EXPOSE 80 443 53/udp 53/tcp
ENV KAZARI_DATA_DIR=/var/lib/kazari
# The admin socket in the data volume needs no token.
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --start-interval=1s --retries=3 \
    CMD ["/usr/local/bin/kazari", "admin", "health"]
ENTRYPOINT ["/usr/local/bin/kazari"]
# serve reads /etc/kazari/kazari.yaml when it is mounted, else the KAZARI_* environment.
CMD ["serve"]
