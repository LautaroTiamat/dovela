# ClusterFuzzLite build image: the OSS-Fuzz Go builder (tag v1), pinned by
# digest, with the repository copied in. The root .dockerignore keeps .git,
# .env files and local databases out of it.
FROM gcr.io/oss-fuzz-base/base-builder-go@sha256:6ff90cb6a48d67fd9cd0129ddf9b2e38270c22795c2d33f67fc0a703b948dc11
COPY . $SRC/dovela
WORKDIR $SRC/dovela
COPY .clusterfuzzlite/build.sh $SRC/
