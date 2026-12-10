#!/bin/sh
# Runs the benchmarks of the hot paths (what a page view, an API read and a
# tool call pay on every request) in the format benchstat reads. Compare a
# change with the baseline, which is this script's output on main:
#
#   .github/scripts/bench.sh > new.txt
#   go run golang.org/x/perf/cmd/benchstat@latest .claude/bench/hot-paths.txt new.txt
#
# The baseline is rewritten with
#
#   .github/scripts/bench.sh | grep -E '^(goos|goarch|pkg|cpu|Benchmark)' > .claude/bench/hot-paths.txt
#
#   .github/scripts/bench.sh [count]
set -eu

count=${1:-8}
run() {
	pattern=$1
	shift
	go test -run='^$' -bench="$pattern" -benchmem -count="$count" "$@"
}

run '^BenchmarkSiteServe$/^(off|files-2000|members|share-link|encoded|not-modified)$' ./internal/app
run '^BenchmarkAPIGet$' ./internal/app
run '^Benchmark(Serve|ParseHost|CleanPath)$' ./internal/site
run '^BenchmarkCompressedJS$/./^hit$' ./internal/site
run '^BenchmarkResolve$' ./internal/artifact
run '^Benchmark(Chain|RequireBearer|Authenticate|Reserve|Record|ToolCall)$' \
	./internal/middleware ./internal/auth ./internal/user ./internal/oauth ./internal/ratelimit ./internal/views \
	./internal/mcpserver
