#!/bin/sh
# Bursts of large request bodies against the example application in a
# container with 256 MiB of memory: 200 clients sending bodies of 1 MB for
# 10 seconds, three times. The memory guard must keep it alive and answering,
# under its limit. Without the guard (MEMORY_GUARD=false) the kernel kills it
# in the first burst. Needs Go and Docker; the CI runs it.
#
#	sh scripts/load/memory.sh
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
out=$(mktemp -d)
api=dovela-memory-api
net=dovela-memory
cleanup() {
	docker rm -f -v "$api" >/dev/null 2>&1 || true
	docker network rm "$net" >/dev/null 2>&1 || true
	rm -rf "$out"
}
trap cleanup EXIT

export CGO_ENABLED=0
(cd "$root/examples/bookstore" && go build -trimpath -o "$out/bookstore" ./cmd/bookstore)
(cd "$root" && go build -o "$out/burst" scripts/load/burst.go)

key=memory-check-key-0123456789abcdef
docker network create "$net" >/dev/null
docker run -d --name "$api" --network "$net" --memory 256m --memory-swap 256m --cpus 2 --tmpfs /data \
	-v "$out:/o:ro" -e BOOKSTORE_DB=/data/books.db -e API_KEYS="$key" -e DOCS_ENABLED=false \
	-e HTTP_RATE_LIMIT_RPS=0 alpine:3.22 /o/bookstore >/dev/null
i=0
until docker exec "$api" wget -qO- http://127.0.0.1:8080/readyz >/dev/null 2>&1; do
	i=$((i + 1))
	[ "$i" -lt 50 ] || { docker logs "$api"; echo "memory: the application did not start"; exit 1; }
	sleep 0.2
done
docker logs "$api" 2>&1 | grep -q '"dovela: memory guard on"' || { docker logs "$api"; echo "memory: the guard is not on"; exit 1; }

alive() { [ "$(docker inspect -f '{{.State.Running}}' "$api")" = true ]; }
for burst in 1 2 3; do
	result=$(docker run --rm --network "$net" -v "$out:/o:ro" alpine:3.22 /o/burst -u "http://$api:8080/api/v1/books" -k "$key" -c 200 -d 10s)
	if ! alive; then
		echo "memory: burst $burst: $result"
		echo "memory: the application died (killed for lack of memory: $(docker inspect -f '{{.State.OOMKilled}}' "$api"))"
		exit 1
	fi
	peak=$(docker exec "$api" cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo 0)
	echo "memory: burst $burst: $result; peak $((peak / 1048576)) MiB of 256"
	case "$result" in *400=*|*201=*|*503=*) ;; *) echo "memory: no request was answered"; exit 1 ;; esac
done
docker exec "$api" wget -qO- http://127.0.0.1:8080/readyz >/dev/null || { echo "memory: not ready after the bursts"; exit 1; }

# The same with the largest request headers (HTTP_MAX_HEADER_BYTES=262144),
# which every client sends in full with each body: the guard counts them in
# the memory of a connection and accepts fewer connections.
docker rm -f -v "$api" >/dev/null
docker run -d --name "$api" --network "$net" --memory 256m --memory-swap 256m --cpus 2 --tmpfs /data \
	-v "$out:/o:ro" -e BOOKSTORE_DB=/data/books.db -e API_KEYS="$key" -e DOCS_ENABLED=false \
	-e HTTP_RATE_LIMIT_RPS=0 -e HTTP_MAX_HEADER_BYTES=262144 alpine:3.22 /o/bookstore >/dev/null
i=0
until docker exec "$api" wget -qO- http://127.0.0.1:8080/readyz >/dev/null 2>&1; do
	i=$((i + 1))
	[ "$i" -lt 50 ] || { docker logs "$api"; echo "memory: the application did not start with large headers"; exit 1; }
	sleep 0.2
done
for burst in 1 2; do
	result=$(docker run --rm --network "$net" -v "$out:/o:ro" alpine:3.22 /o/burst -u "http://$api:8080/api/v1/books" -k "$key" -c 200 -d 10s -H 250000)
	if ! alive; then
		echo "memory: headers, burst $burst: $result"
		echo "memory: the application died (killed for lack of memory: $(docker inspect -f '{{.State.OOMKilled}}' "$api"))"
		exit 1
	fi
	peak=$(docker exec "$api" cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo 0)
	echo "memory: headers, burst $burst: $result; peak $((peak / 1048576)) MiB of 256"
	case "$result" in *400=*|*201=*|*503=*) ;; *) echo "memory: no request was answered"; exit 1 ;; esac
done
docker exec "$api" wget -qO- http://127.0.0.1:8080/readyz >/dev/null || { echo "memory: not ready after the bursts with large headers"; exit 1; }

# Over HTTP/2 a connection holds the headers of every request it runs at
# once. With the largest headers and 100 requests for each connection, no cap
# on connections that 256 MiB allow covers them: the application must not
# start, and must say what to set.
docker rm -f -v "$api" >/dev/null
refused=$(docker run --rm --network "$net" --memory 256m --memory-swap 256m -v "$out:/o:ro" -e BOOKSTORE_DB=/tmp/books.db \
	-e API_KEYS="$key" -e DOCS_ENABLED=false -e HTTP_H2C=true -e HTTP_MAX_HEADER_BYTES=262144 alpine:3.22 /o/bookstore 2>&1) &&
	{ echo "memory: the application started with headers over HTTP/2 that no cap covers"; exit 1; }
case "$refused" in *"lower HTTP_H2_MAX_CONCURRENT_STREAMS to 4 or less"*) ;; *) echo "$refused"; echo "memory: the refusal does not say what to set"; exit 1 ;; esac

# With what the refusal says to set, every connection of the cap keeps all
# its requests in progress, each with headers near the limit.
docker run -d --name "$api" --network "$net" --memory 256m --memory-swap 256m --cpus 2 --tmpfs /data \
	-v "$out:/o:ro" -e BOOKSTORE_DB=/data/books.db -e API_KEYS="$key" -e DOCS_ENABLED=false -e HTTP_RATE_LIMIT_RPS=0 \
	-e HTTP_H2C=true -e HTTP_MAX_HEADER_BYTES=262144 -e HTTP_H2_MAX_CONCURRENT_STREAMS=4 alpine:3.22 /o/bookstore >/dev/null
i=0
until docker exec "$api" wget -qO- http://127.0.0.1:8080/readyz >/dev/null 2>&1; do
	i=$((i + 1))
	[ "$i" -lt 50 ] || { docker logs "$api"; echo "memory: the application did not start with HTTP/2"; exit 1; }
	sleep 0.2
done
for burst in 1 2; do
	result=$(docker run --rm --network "$net" -v "$out:/o:ro" alpine:3.22 /o/burst -u "http://$api:8080/api/v1/books" -k "$key" -c 32 -s 4 -d 8s -H 250000)
	if ! alive; then
		echo "memory: HTTP/2, burst $burst: $result"
		echo "memory: the application died (killed for lack of memory: $(docker inspect -f '{{.State.OOMKilled}}' "$api"))"
		exit 1
	fi
	peak=$(docker exec "$api" cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo 0)
	echo "memory: HTTP/2, burst $burst: $result; peak $((peak / 1048576)) MiB of 256"
	case "$result" in *400=*|*201=*|*503=*) ;; *) echo "memory: no request was answered"; exit 1 ;; esac
done
docker exec "$api" wget -qO- http://127.0.0.1:8080/readyz >/dev/null || { echo "memory: not ready after the bursts over HTTP/2"; exit 1; }
echo "memory: ok"
