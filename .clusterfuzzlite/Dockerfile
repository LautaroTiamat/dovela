# ClusterFuzzLite build image: the OSS-Fuzz Go builder (tag v1), pinned by
# digest, with the repository copied in. The root .dockerignore keeps .git,
# .env files and local databases out of it.
FROM gcr.io/oss-fuzz-base/base-builder-go@sha256:01d80d3d1362fff08eae215139e7ffc5e4d8b161bab934d78fb383fee339c192
COPY . $SRC/dovela
WORKDIR $SRC/dovela
COPY .clusterfuzzlite/build.sh $SRC/
