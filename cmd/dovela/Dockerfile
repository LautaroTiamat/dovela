# The dovela CLI in a container, for projects that do not install Go tools.
#
#   docker build -f cmd/dovela/Dockerfile -t dovela .
#   docker run --rm -v "$PWD:/src" -w /src dovela check
#
# The image contains the Go toolchain, because the analyzer type-checks the
# project with it.
FROM golang:1.27-alpine AS build
WORKDIR /dovela
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/dovela ./cmd/dovela

FROM golang:1.27-alpine
RUN adduser -D -u 10001 dovela
COPY --from=build /out/dovela /usr/local/bin/dovela
USER dovela
ENV GOCACHE=/tmp/go-cache GOMODCACHE=/tmp/go-mod
WORKDIR /src
ENTRYPOINT ["dovela"]
CMD ["help"]
