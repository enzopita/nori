#!/bin/sh
# Runs one part of the tests of every package. For the first of four parts:
#
#   scripts/test-part.sh 1 4
#
# With NORI_TEST_PODMAN, it runs one part of the tests that use the real Podman and
# systemd. With NORI_TEST_RACE, it looks for data races: the parts share the tests that
# drive nori, and the first one also runs the tests of the other packages. What comes
# after the two numbers goes to go test, such as -skip and a pattern, which leaves those
# tests out of every part.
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
shift 2

# They mostly wait, so more of them run at the same time than there are processors. With the
# race detector, they need the processors.
[ -n "${NORI_TEST_RACE:-}" ] || set -- -parallel 8 "$@"
names='^(Test|Fuzz|Example)' packages=./...
if [ -n "${NORI_TEST_PODMAN:-}" ]; then
  names='^TestPodman' packages=./test
  set -- -v "$@"
elif [ -n "${NORI_TEST_RACE:-}" ]; then
  # The tests in ./test build a nori that finds data races. The others are in the program
  # that they test, and take a minute together.
  packages=./test
  if [ "$part" = 1 ]; then
    others=$(go list ./... | grep -v '/test$')
    go test -race -count=1 "$@" $others
  fi
fi

listed=$(go test -list "$names" "$packages") || fail "go cannot list the tests: $listed"
# Tests that need the same time often have names that begin alike, so neighbors go to
# different parts.
chosen=$(printf '%s\n' "$listed" | grep -E "$names" | LC_ALL=C sort -u |
  awk -v part="$part" -v parts="$parts" 'NR % parts == part % parts' | paste -sd '|' -)
[ -n "$chosen" ] || fail "part $part of $parts has no tests"
# With the race detector, a part takes more than the default of 10 minutes in CI.
exec go test -count=1 -timeout 20m -run "^($chosen)\$" "$@" "$packages"
