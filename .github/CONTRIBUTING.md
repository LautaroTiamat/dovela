# Contributing

**English** · [Español](../docs/es/CONTRIBUTING.md)

Thank you for your interest in contributing. Two rules are more important than all others:

1. **Never break compatibility.** Before you change anything exported, the manifest, `dovela.json`, error codes, rule IDs or the CLI, read [docs/COMPATIBILITY.md](../docs/COMPATIBILITY.md).
2. **Keep the defaults safe.** A new option must not weaken security unless the user turns it on explicitly.

## Development

The repository contains several modules:

- the framework, at the root;
- the integrations in `contrib/` (`gormdovela`, `sqldovela`, `oidcdovela`, `redisdovela`, `rabbitdovela`, `kafkadovela`, `oteldovela`, `grpcdovela`, `wsdovela`), each with its own dependencies;
- `messaging/`, which contains the outbox, the relay and the consumer;
- the examples `examples/bookstore` and `examples/bookstore-sql`;
- `site/`, which builds the website from the documents.

`replace` directives connect these modules, so every change is tested across all of them. All modules are released together under one version. [RELEASING.md](../docs/RELEASING.md) explains how a release is tagged. [COMPATIBILITY.md](../docs/COMPATIBILITY.md) explains what each module promises.

From the root of the repository, run the same commands as the `test` job of CI:

```sh
test -z "$(gofmt -l .)"           # every file is formatted
go vet ./... && go test ./...
for m in messaging contrib/*/; do (cd "$m" && go vet ./... && go test ./...); done
for e in examples/bookstore examples/bookstore-sql; do (cd "$e" && go tool dovela check && go vet ./... && go test ./...); done
sh scripts/scaffold-check.sh    # the project of dovela new builds and passes its checks
go run scripts/docs/examples.go # the Go examples of the docs compile
(cd site && go run . -check)    # the website builds and its links resolve
```

CI also runs the tests with `-race`. This flag needs cgo and a C compiler. Add it if your machine has a C compiler. The `test` job also runs `go run scripts/wiki/wiki.go -check`. This command checks that every relative link and anchor of the documents resolves, and that each document has a Spanish version with the same headings and the same number of code blocks.

You only need Docker installed. The same commands run in a Go container. The volume keeps the downloaded modules between runs:

```sh
docker run --rm -v "$PWD:/src" -w /src -v dovela-gomod:/go/pkg/mod golang:1.27-alpine \
  sh -c 'go vet ./... && go test ./...'
```

In Git Bash on Windows, set `MSYS_NO_PATHCONV=1` and use `"$(pwd -W)"` instead of `"$PWD"`. This keeps the paths unchanged when they reach Docker. `scripts/security/security.sh` uses the same approach.

Some tests need real servers, and they are skipped when the servers are not available. These are the integration tests of `contrib/sqldovela` and `contrib/gormdovela`, which use PostgreSQL, MySQL and SQL Server and run with `-tags integration`. They also include the tests of `contrib/redisdovela` (Valkey), `contrib/rabbitdovela` and `contrib/kafkadovela`. The `databases` job of [ci.yml](workflows/ci.yml) shows the server images. It also shows the variables that point the tests to those servers (`SQLDOVELA_PG_HOST`, `REDISDOVELA_URL`, `RABBITDOVELA_URL`, `KAFKADOVELA_BROKERS`…). `sh scripts/load/memory.sh` runs the `memory` job. This job sends bursts of large request bodies to the example application, which runs in a container limited to 256 MiB. The memory guard must keep the application running during these bursts. The script needs Go and Docker.

## Changes

- **New rule:** Add the rule to `analyzer.Rules`. Add a case to `ruleCases` in `internal/analyzer/analyzer_test.go`. Document the rule in `docs/RULES.md`. The tests fail until all three are in place.
- **Public API addition:** Run `go test -run TestAPICompatibility -update` in the module that changed, and commit its `api/v1.txt` file. A new method on an existing interface is rejected. Add a separate interface instead (see [COMPATIBILITY.md](../docs/COMPATIBILITY.md#for-contributors)).
- **Generated code that uses new runtime API:** This includes any new `rt` helper. If the last release does not have the new API, raise `rt.Generation`. Then run `go test ./internal/codegen -run TestGeneratedAPIRecorded -record` and commit `internal/codegen/testdata/generated_api.txt`. See [generations](../docs/COMPATIBILITY.md#generations-of-generated-code).
- **User-visible change:** Add an entry to `CHANGELOG.md`.
- **Documentation:** Every document exists in English (`README.md`, `docs/`) and in Spanish (`README.es.md`, `docs/es/`). Both versions use the same file names and have the same sections in the same order. Update both languages in the same pull request.
- **Project template** (`internal/scaffold/template`): `sh scripts/scaffold-check.sh` creates a project from the template. It then checks that the project generates its code, builds and passes its tests, in the same way as CI.
- **Examples in the docs:** CI compiles every Go block in the READMEs and in `docs/`, in both languages (`go run scripts/docs/examples.go`). It reports each error at the matching line of the document. An example may leave out code with `...`. It may also use the usual variables (`svc`, `ctx`, `tel`…) and omit the imports of the framework's packages. If an example uses anything else from the surrounding application, declare it in [scripts/docs/context.txtar](../scripts/docs/context.txtar). Put it in a section named after the English document and a piece of text from the example. The Spanish copy of the example uses the same section.
- **Checks:** CI also runs `go mod tidy -diff` in every module on the two newest Go releases. On the newest release, it also runs [staticcheck](https://staticcheck.dev) in every module, and govulncheck in the root, `messaging` and `contrib` modules. To silence a staticcheck finding, use a `//lint:ignore` comment that explains the reason. Do not silence findings in any other way.
- **Security checks:** CI runs [gosec](https://github.com/securego/gosec), CodeQL and ClusterFuzzLite. Before you submit a change that affects input handling, authentication or the documentation UI, run these tools on your machine, in containers:

  ```sh
  sh scripts/security/security.sh gosec          # a minute
  sh scripts/security/security.sh codeql         # the first run downloads the CodeQL bundle (about 2.5 GB unpacked)
  sh scripts/security/security.sh fuzz 60        # builds every fuzz test as CI does, then 60 s each
  sh scripts/security/security.sh all 60         # the three above
  sh scripts/security/security.sh clean          # removes the volumes and images they create
  ```

  The results are written to `.security/`, which git ignores. The gosec and CodeQL results are compared with [scripts/security/baseline.txt](../scripts/security/baseline.txt). This file lists the results that were already reviewed, with the reason why each one is safe. Any other result makes the command fail. A new gosec result also makes the `gosec` job of CI fail. Fix the problem, or add the result to the baseline with a reason that applies to the whole file. In either case, mention it in the pull request. When a fuzzer crashes, it saves its input in `.security/crashes/`. When you fix the bug, add that input as a seed (`f.Add`) of the fuzz test. `TestSecurityToolVersions` makes sure that the script and CI use the same gosec version.
- **Style:** Run `gofmt`. Write comments and code in English, for a reader who sees the code for the first time.
