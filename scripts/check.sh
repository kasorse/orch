#!/bin/sh
# The repository's gates: build, vet, test and gofmt in the core module only. bench/ is a
# separate module and is left out; test it by hand with `cd bench && go test ./...`.
# CLAUDE.md, the operator and
# the orchestrator's test.command all run this one script. ORCH_TEST_FILTER, which only the
# implement session's run_tests sets, narrows `go test` to the tests it names (-run); the
# other gates still run in full.
#
# test/integration runs its tests one at a time (t.Setenv and os.Chdir change the whole process),
# so without a filter its test binary is built once and its tests are split across up to 8
# processes, each with its own environment and working directory, beside the other packages.
set -e
cd "$(dirname "$0")/.."
go build ./...
go vet ./...

it=./test/integration
if [ -n "$ORCH_TEST_FILTER" ]; then
	go test ./... -run "$ORCH_TEST_FILTER"
else
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	go test -c -o "$tmp/it.test" "$it"
	shards=$(nproc 2>/dev/null || echo 4)
	[ "$shards" -gt 8 ] && shards=8
	# Round-robin, so the slow neighbours (TestStoryRun_*) land in different shards.
	(cd "$it" && "$tmp/it.test" -test.list '.*') | grep '^Test' |
		awk -v n="$shards" -v d="$tmp" '{ f = d "/shard" (NR % n); printf "%s%s", (seen[f]++ ? "|" : ""), $0 > f }'
	for list in "$tmp"/shard*; do
		(cd "$it" && "$tmp/it.test" -test.timeout 10m -test.run "^($(cat "$list"))\$" >"$list.out" 2>&1; echo $? >"$list.rc") &
	done
	status=0
	go test $(go list ./... | grep -v '/test/integration$') || status=1
	wait
	for list in "$tmp"/shard?; do
		if [ "$(cat "$list.rc")" != 0 ]; then
			cat "$list.out"
			status=1
		fi
	done
	[ "$status" = 0 ] && echo "ok  	github.com/kasorse/orch/test/integration	($shards shards)"
	[ "$status" = 0 ] || exit 1
fi

unformatted=$(gofmt -l .)
if [ -n "$unformatted" ]; then
	echo "gofmt -l: these files need formatting:" >&2
	echo "$unformatted" >&2
	exit 1
fi
