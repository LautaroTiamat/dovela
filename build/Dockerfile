# The dovela CLI in a container, for projects that do not install Go tools.
#
#   docker build -f build/Dockerfile -t dovela .
#   docker run --rm -v "$PWD:/src" -w /src dovela check
#
# The image contains the Go toolchain, because the analyzer type-checks the
# project with it. Releases publish it as ghcr.io/lautarotiamat/dovela.
#
# It is not next to the command: "go mod vendor" copies every file of a package
# directory, and scanners would report this image in projects that vendor Dovela.
#
# The base images are pinned by digest; Dependabot keeps them current. The
# command is built on the machine that builds the image, for the platform of
# the image (docker buildx build --platform).
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH
WORKDIR /dovela
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/dovela ./cmd/dovela

FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa
RUN adduser -D -u 10001 dovela
COPY --from=build /out/dovela /usr/local/bin/dovela
USER dovela
ENV GOCACHE=/tmp/go-cache GOMODCACHE=/tmp/go-mod
WORKDIR /src
ENTRYPOINT ["dovela"]
CMD ["help"]
