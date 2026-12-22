#!/usr/bin/env bash
#
# retry.sh — run a command that asks a registry, again while it fails.
#
#   scripts/retry.sh <command> [args...]
#
# For a command of a publishing workflow's that reads what was pushed a moment
# before. The registry can still answer "not found" then, so the command is run
# up to five times, five seconds apart, which is 20 seconds for the registry to
# show what it took. Every command given to it must be safe to repeat.
#
# Only the run that succeeds has its output passed on, so a caller reading a
# digest there reads no failed run's. A failed run is one line on stderr, and
# the last one an error annotation, which ends at the first newline.
#
# crewlet/crewlet and crewlet/crewlet-operator hold this same file: change both.
set -euo pipefail

if [ "$#" -eq 0 ]; then
	echo "usage: retry.sh <command> [args...]" >&2
	exit 2
fi
runs=5 pause=5

out="$(mktemp)" err="$(mktemp)"
trap 'rm -f "$out" "$err"' EXIT

for ((n = 1; n <= runs; n++)); do
	if "$@" >"$out" 2>"$err"; then
		cat "$err" >&2
		cat "$out"
		exit 0
	fi
	error="$(tr '\n' ' ' <"$err")"
	if [ "$n" -lt "$runs" ]; then
		echo "$*: run $n of $runs failed, the next in ${pause}s: $error" >&2
		sleep "$pause"
	fi
done
echo "::error::$* failed $runs times: $error" >&2
exit 1
