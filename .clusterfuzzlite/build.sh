#!/bin/bash -eu
# Builds every native Go fuzz test of the repository for ClusterFuzzLite.
#
# Every module (the root, contrib/*, examples/*) is visited, and every
# `func FuzzXxx(f *testing.F)` in the _test.go files of its packages becomes
# a libFuzzer target named after its package directory: FuzzParse in rt/ is
# rt_FuzzParse, FuzzServe in the root is dovela_FuzzServe, FuzzRequest in
# contrib/grpcdovela/ is contrib_grpcdovela_FuzzRequest. New fuzz tests are
# picked up without editing this file, and one that does not build fails
# the job.
#
# compile_native_go_fuzzer (go-118-fuzz-build) compiles the file that
# declares the fuzz test with its "testing" import replaced by
# github.com/AdamKorcz/go-118-fuzz-build/testing. The other test files of
# the package are renamed here so their helpers compile too, with the real
# "testing". So, in the file of a fuzz test:
#   - never pass t or f to a helper that takes testing.TB, *testing.T or
#     *testing.F (the types differ): keep such helpers in the same file;
#   - use only the methods the replacement has (Fatal, Error, Log, Skip,
#     Helper, Cleanup, TempDir, Run...; not Context or ArtifactDir), also
#     in the Test functions of that file;
#   - give the fuzz test a name no other fuzz test of its package or of a
#     package below it has (compile_native_go_fuzzer searches recursively).
# Fuzz tests of external test packages (package foo_test) are built from a
# copy of their file in a package of their own, so they may use only the
# exported API and the helpers of their own file.
#
# Every change made here (go.mod, go.sum, renames, copies) stays inside the
# build container: nothing is committed.

# Fuzz tests that break the rules above, skipped until they are fixed
# (space separated, with a space at both ends). Keep it empty.
skip=" "

cd "$SRC/dovela"
repo=$PWD

# fuzzer_name prints the target name of fuzz test $2 in package directory $1.
fuzzer_name() {
	local rel=${1#"$repo"}
	rel=${rel#/}
	rel=${rel:-dovela}
	rel=$(printf '%s' "$rel" | tr -c 'A-Za-z0-9_\n' '_')
	printf '%s_%s' "$rel" "$2"
}

# is_external reports whether test file $1 belongs to an external test
# package (package foo_test).
is_external() { grep -qE '^package [A-Za-z0-9_]+_test$' "$1"; }

# promote renames the other test files of the package of $1 (internal test
# package only) so they no longer end in _test.go: the fuzz test can then use
# their helpers. They keep the real "testing" package.
promote() {
	local f
	for f in "$(dirname "$1")"/*_test.go; do
		if [ "$f" != "$1" ] && [ -f "$f" ] && ! is_external "$f"; then
			mv "$f" "${f%_test.go}_cflitetest.go"
		fi
	done
}

# demote undoes promote in directory $1.
demote() {
	local f
	for f in "$1"/*_cflitetest.go; do
		if [ -f "$f" ]; then
			mv "$f" "${f%_cflitetest.go}_test.go"
		fi
	done
}

built=0
for gomod in $(find . -name go.mod -not -path '*/testdata/*' | sort); do
	mod_dir=$(dirname "$gomod")
	pushd "$mod_dir" >/dev/null

	# The packages of this module only: nested modules list their own.
	targets=()
	for pkg_dir in $(go list -f '{{.Dir}}' ./...); do
		for file in "$pkg_dir"/*_test.go; do
			[ -f "$file" ] || continue
			funcs=$(sed -n -E 's/^func (Fuzz[A-Za-z0-9_]*)\([A-Za-z_][A-Za-z0-9_]* \*testing\.F\).*/\1/p' "$file")
			[ -n "$funcs" ] || continue
			target_dir=$pkg_dir
			if is_external "$file"; then
				target_dir=$pkg_dir/cflitefuzz_$(basename "$file" .go)
				mkdir -p "$target_dir"
				sed -E 's/^package [A-Za-z0-9_]+_test$/package cflitefuzz/' "$file" >"$target_dir/$(basename "$file")"
				file=$target_dir/$(basename "$file")
			fi
			for fn in $funcs; do
				targets+=("$file $fn $(fuzzer_name "$pkg_dir" "$fn")")
			done
		done
	done

	if [ ${#targets[@]} -gt 0 ]; then
		# The fuzzing replacement of package testing, at a fixed version; the
		# module's go.mod and go.sum change inside this container only.
		go get github.com/AdamKorcz/go-118-fuzz-build/testing@v0.0.0-20250520111509-a70c2aa677fa
		for t in "${targets[@]}"; do
			read -r file fn name <<<"$t"
			if [[ $skip == *" $name "* ]]; then
				echo "skipping $name: see the list at the top of build.sh"
				continue
			fi
			echo "building $name"
			promote "$file"
			compile_native_go_fuzzer "$(go list -f '{{.ImportPath}}' "$(dirname "$file")")" "$fn" "$name"
			demote "$(dirname "$file")"
			built=$((built + 1))
		done
	fi
	popd >/dev/null
done

echo "built $built fuzzers"
[ "$built" -gt 0 ]
