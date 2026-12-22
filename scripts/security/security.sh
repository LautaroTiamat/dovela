#!/bin/sh
# Runs the security tools of CI on this machine, in containers: nothing is
# installed outside Docker. Works on Linux, macOS and Git Bash on Windows.
#
#   sh scripts/security/security.sh gosec          gosec on the root and contrib modules
#   sh scripts/security/security.sh codeql         CodeQL, security-extended queries, every module
#   sh scripts/security/security.sh fuzz [seconds] the ClusterFuzzLite build of every fuzz test,
#                                                  then each fuzzer for [seconds] (default 60)
#   sh scripts/security/security.sh all [seconds]  the three above
#   sh scripts/security/security.sh clean          removes the volumes and images these create
#
# Results go to .security/ (ignored by git). gosec and CodeQL results are
# compared with scripts/security/baseline.txt, which lists the results already
# reviewed and why each is not a vulnerability; anything else is marked NEW
# and makes the command fail. The fuzz run fails on any crash and keeps the
# crashing inputs in .security/crashes/.
#
# Docker resources, all removed by "clean": the volumes dovela-sec-gomod,
# dovela-sec-gocache, dovela-sec-codeql (the CodeQL bundle, about 2.5 GB) and
# dovela-sec-cflite, and the images dovela-cflite:local and the
# ClusterFuzzLite base image (about 3.8 GB).
set -eu

gosec_version=v2.30.0
codeql_version=2.27.7
# The digest GitHub publishes for codeql-bundle-linux64.tar.gz of that release.
codeql_sha256=3305b7323394d5a0e31b1804bdb6869ecb79417d14b8a7d1ae66e5fdc347ff60
go_image=golang:1.27-alpine

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
# Git Bash: Docker needs Windows paths, and must not have them rewritten.
if (cd "$root" && pwd -W) >/dev/null 2>&1; then
	root=$(cd "$root" && pwd -W)
	export MSYS_NO_PATHCONV=1
fi
out=$root/.security
mkdir -p "$out"

go_run() {
	docker run --rm -v "$root":/src:ro -v "$out":/out \
		-v dovela-sec-gomod:/go/pkg/mod -v dovela-sec-gocache:/root/.cache/go-build \
		-e GOTOOLCHAIN=local -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 "$@"
}

# summarize prints SARIF results against the baseline; it fails on new ones.
summarize() {
	go_run -w /src/scripts/security "$go_image" go run summary.go -baseline baseline.txt "$@"
}

run_gosec() {
	echo "== gosec $gosec_version"
	go_run "$go_image" sh -c '
		set -e
		go install github.com/securego/gosec/v2/cmd/gosec@'"$gosec_version"'
		cp -r /src /work
		cd /work
		rm -f /out/gosec*.sarif
		# One run from the root reaches the contrib modules too, with paths
		# from the root. gosec exits 1 when it finds anything: the baseline
		# decides.
		/go/bin/gosec -quiet -exclude-generated -tests=false -fmt=sarif -out=/out/gosec.sarif ./... || true'
	summarize /out/gosec.sarif
}

run_codeql() {
	echo "== CodeQL $codeql_version"
	docker run --rm -v dovela-sec-codeql:/opt "$go_image" sh -c '
		set -e
		[ "$(cat /opt/version 2>/dev/null)" = "'"$codeql_version"'" ] && exit 0
		echo "downloading the CodeQL bundle"
		rm -rf /opt/codeql /opt/version
		wget -q -O /tmp/b.tgz https://github.com/github/codeql-action/releases/download/codeql-bundle-v'"$codeql_version"'/codeql-bundle-linux64.tar.gz
		echo "'"$codeql_sha256"'  /tmp/b.tgz" | sha256sum -c >/dev/null || { echo "the CodeQL bundle does not match its checksum" >&2; exit 1; }
		tar xzf /tmp/b.tgz -C /opt
		echo "'"$codeql_version"'" >/opt/version'
	# The Debian image: the CodeQL bundle needs glibc.
	go_run -v dovela-sec-codeql:/opt "${go_image%-alpine}" sh -c '
		set -e
		cp -r /src /work
		cat >/tmp/build.sh <<"EOF"
#!/bin/sh
cd /work
for m in . messaging contrib/* examples/* site; do (cd "$m" && go build ./...) || exit 1; done
EOF
		chmod +x /tmp/build.sh
		/opt/codeql/codeql database create /tmp/db --language=go --source-root=/work --command=/tmp/build.sh >/out/codeql-create.log 2>&1 ||
			{ tail -30 /out/codeql-create.log; exit 1; }
		/opt/codeql/codeql database analyze /tmp/db codeql/go-queries:codeql-suites/go-security-extended.qls \
			--format=sarif-latest --output=/out/codeql.sarif --threads=0 >/out/codeql-analyze.log 2>&1 ||
			{ tail -30 /out/codeql-analyze.log; exit 1; }'
	summarize /out/codeql.sarif
}

run_fuzz() {
	seconds=${1:-60}
	echo "== ClusterFuzzLite, ${seconds}s per fuzzer"
	docker build -q -t dovela-cflite:local -f "$root/.clusterfuzzlite/Dockerfile" "$root" >/dev/null
	docker run --rm -e SANITIZER=address -e FUZZING_ENGINE=libfuzzer -e FUZZING_LANGUAGE=go -e ARCHITECTURE=x86_64 \
		-v dovela-sec-cflite:/out dovela-cflite:local compile >"$out/cflite-build.log" 2>&1 ||
		{ tail -30 "$out/cflite-build.log"; exit 1; }
	grep '^built' "$out/cflite-build.log"
	rm -rf "$out/crashes"
	mkdir -p "$out/crashes"
	docker run --rm -v dovela-sec-cflite:/out -v "$out/crashes":/crashes dovela-cflite:local bash -c '
		failed=0
		for f in /out/*; do
			[ -f "$f" ] && [ -x "$f" ] || continue
			case "$f" in *.so | *.zip | *.options | *.dict | *llvm-symbolizer*) continue ;; esac
			name=$(basename "$f")
			log=$("$f" -max_total_time='"$seconds"' -rss_limit_mb=2560 -print_final_stats=1 -artifact_prefix="/crashes/$name-" 2>&1)
			code=$?
			echo "$name: exit $code, $(echo "$log" | sed -n "s/^stat::number_of_executed_units: *//p") runs"
			if [ $code -ne 0 ]; then
				failed=1
				echo "$log" >"/crashes/$name.log"
				echo "$log" | grep -E -A12 "^panic|ERROR:" | head -30
			fi
		done
		exit $failed' || { echo "a fuzzer crashed: inputs and logs are in .security/crashes/" >&2; exit 1; }
}

clean() {
	docker volume rm -f dovela-sec-gomod dovela-sec-gocache dovela-sec-codeql dovela-sec-cflite >/dev/null
	docker image rm -f dovela-cflite:local >/dev/null 2>&1 || true
	base=$(sed -n 's/^FROM *//p' "$root/.clusterfuzzlite/Dockerfile" | head -1)
	docker image rm -f "$base" >/dev/null 2>&1 || true
	echo "removed the volumes and images of scripts/security/security.sh"
}

cmd=${1:-}
[ $# -gt 0 ] && shift
case "$cmd" in
gosec) run_gosec ;;
codeql) run_codeql ;;
fuzz) run_fuzz "${1:-60}" ;;
all)
	status=0
	run_gosec || status=1
	run_codeql || status=1
	run_fuzz "${1:-60}" || status=1
	exit $status
	;;
clean) clean ;;
*)
	sed -n '5,10p' "$0" | sed 's/^# \{0,1\}//' >&2
	exit 2
	;;
esac
