#!/bin/sh
# scaffold-check.sh: creates a project with `dovela new`, points it at this
# checkout, generates its code as its generate service does, and runs
# dovela check, go vet, its tests and a build. A template that drifts from the
# API fails here instead of in a user's first project. CI runs it; run it from
# the root of the repository (Go in a container works too):
#
#	sh scripts/scaffold-check.sh
set -eu
root=$(pwd)
[ -f "$root/cmd/dovela/main.go" ] || { echo "scaffold-check: run it from the root of the repository" >&2; exit 2; }
work=$(mktemp -d)
trap 'rm -rf "${work:?}"' EXIT

go build -o "$work/dovela" ./cmd/dovela
"$work/dovela" new -module example.com/todo "$work/todo" >/dev/null
cd "$work/todo"
# Dovela is not fetched from the proxy: the project uses this checkout.
for m in "" /contrib/gormdovela /contrib/sqldovela; do
	go mod edit -replace "github.com/LautaroTiamat/dovela$m=$root$m"
done
# The first tidy tolerates the missing internal/dovelagen; the second one adds
# what the generated code imports.
go mod tidy -e >/dev/null 2>&1 || true
go tool dovela generate
go mod tidy
go tool dovela check
go vet ./...
go test -count=1 ./...
go build -o /dev/null ./cmd/api
echo "scaffold-check: the project of dovela new builds and passes its checks"
