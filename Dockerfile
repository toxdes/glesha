# Compile release binaries and build downloadable artifacts.

FROM --platform=$BUILDPLATFORM golang:1.25-bookworm AS compile
ARG VERSION=dev
ARG GIT_SHA=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN set -eux; \
    mkdir -p /build; \
    for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do \
        os="${target%/*}"; \
        arch="${target#*/}"; \
        ext=""; \
        [ "$os" = "windows" ] && ext=".exe"; \
        CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
            -ldflags "-s -w -X main.VERSION=${VERSION} -X main.GIT_SHA=${GIT_SHA}" \
            -o "/build/glesha-${os}-${arch}${ext}" .; \
    done

FROM debian:bookworm-slim AS downloads-build
RUN apt-get update && apt-get install -y --no-install-recommends python3 \
    && rm -rf /var/lib/apt/lists/*
ARG VERSION=dev
WORKDIR /work
RUN mkdir -p binaries
COPY LICENSE config-sample.toml ./
COPY man/ ./man/
COPY packaging/prepare_archive.py packaging/install.txt packaging/install-macos.txt \
    packaging/install-windows.txt ./packaging/
COPY --from=compile /build/glesha-linux-amd64 /work/binaries/linux-amd64
COPY --from=compile /build/glesha-linux-arm64 /work/binaries/linux-arm64
COPY --from=compile /build/glesha-darwin-amd64 /work/binaries/macos-amd64
COPY --from=compile /build/glesha-darwin-arm64 /work/binaries/macos-arm64
COPY --from=compile /build/glesha-windows-amd64.exe /work/binaries/windows-amd64.exe
RUN python3 packaging/prepare_archive.py --downloads --version "$VERSION" \
    --binaries /work/binaries --output /out

FROM scratch AS downloads
COPY --from=downloads-build /out/ /
