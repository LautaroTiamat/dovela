# ClusterFuzzLite build image: the OSS-Fuzz Go builder (tag v1), pinned by
# digest, with the repository copied in. The root .dockerignore keeps .git,
# .env files and local databases out of it.
FROM gcr.io/oss-fuzz-base/base-builder-go@sha256:637006806544485983266d85ac381017d622521e489ec27acd81bb8a0574f99c
COPY . $SRC/dovela
WORKDIR $SRC/dovela
COPY .clusterfuzzlite/build.sh $SRC/
