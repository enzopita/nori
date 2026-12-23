#!/bin/sh
# Runs one part of the tests of every package. For the first of four parts:
#
#   scripts/test-part.sh 1 4
#
# It asks go which tests there are, so each one is in exactly one part, and a new one
# needs no change here.
set -eu

fail() { echo "test-part.sh: $1" >&2; exit 1; }

part=${1:-} parts=${2:-}
for number in "$part" "$parts"; do
  case $number in '' | 0* | *[!0-9]*) fail 'choose a part and how many there are, as in "1 4"' ;; esac
done
[ "$part" -le "$parts" ] || fail "there is no part $part of $parts"

listed=$(go test -list '^(Test|Fuzz|Example)' ./...) || fail "go cannot list the tests: $listed"
# Tests that need the same time often have names that begin alike, so neighbors go to
# different parts.
chosen=$(printf '%s\n' "$listed" | grep -E '^(Test|Fuzz|Example)' | LC_ALL=C sort -u |
  awk -v part="$part" -v parts="$parts" 'NR % parts == part % parts' | paste -sd '|' -)
[ -n "$chosen" ] || fail "part $part of $parts has no tests"
# With the race detector, a part takes almost the default of 10 minutes in CI.
exec go test -count=1 -timeout 20m -run "^($chosen)\$" ./...
