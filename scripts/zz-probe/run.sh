#!/bin/bash
# Temporary: compares the memory of several builds of nori on the computers of CI.
set -eu
mode=$1 here=$PWD
mkdir -p dist probe-out
flags=(-trimpath -ldflags=-s)
export CGO_ENABLED=0
put() { for f in scripts/zz-probe/$2-*.go.txt; do name=${f##*/$2-}; cp "$f" "$1/$3/${name%.txt}"; done; }
build() { go build -C "$1" "${flags[@]}" -o "$here/dist/$2" ./cmd/nori; }
percent() { sed -i "s/^\tgarbagePercent = .*/\tgarbagePercent = $1/" ../head/internal/memory/memory.go; }
unread() { sed -i "s/^\tmaxUnread = .*/\tmaxUnread = $1 << 10/" ../head/internal/link/link.go; }

git worktree add -q ../head HEAD
put . test test
sed -i 's/"secrets": startWithLargeSecrets,/"secrets": startWithLargeSecrets, "import": startAfterTheLargestImport,/' test/zz_probe_test.go
go test -tags probe -c -o dist/test.bin ./test

probe() { # binary case samples [signal]
  (cd test && NORI_TEST_RELEASE=1 PROBE_BINARY="$here/dist/$1" PROBE_CASE=$2 PROBE_N=$3 PROBE_SIGNAL=${4:-} PROBE_OUT="$here/probe-out" \
    timeout 400 ../dist/test.bin -test.run '^TestProbe$' -test.parallel 4 2>&1 | grep -aE 'READING|CPU|PROBE|INSIDE|FAIL|panic|_test.go' | sed "s/^/$1 /") || true
}
# Go looks for the released binary there before a test can choose another one.
released="dist/nori-linux-$(go env GOARCH)"

if [ "$mode" = inside ]; then
  source=$(go env GOROOT)/src/runtime/mgcscavenge.go
  cat "$source" scripts/zz-probe/dump.go.txt > /tmp/dump.go
  echo "{\"Replace\":{\"$source\":\"/tmp/dump.go\"}}" > /tmp/overlay.json
  flags=(-overlay /tmp/overlay.json -tags probe -trimpath "-ldflags=-s -checklinkname=0")
  put ../head memory internal/memory; put ../head store internal/store
  percent 20; build ../head nori-inside; cp dist/nori-inside "$released"
  for case in followers import idle; do probe nori-inside $case 4 1; done
  rm -rf probe-out/*
  printf '#!/bin/sh\nGODEBUG=memprofilerate=1 exec %s "$@"\n' "$here/dist/nori-inside" > dist/nori-profile; chmod +x dist/nori-profile
  for case in followers import idle; do
    probe nori-profile $case 1 1 | cut -c1-400
    for f in probe-out/server-*.heap probe-out/agent-*.heap; do
      echo "=== $case $f"; go tool pprof -sample_index=inuse_space -top -nodecount=45 "$f" 2>/dev/null | cut -c1-170
      echo "=== cumulative"; go tool pprof -sample_index=inuse_space -top -cum -nodecount=70 "$f" 2>/dev/null | grep -v ' runtime\.' | cut -c1-170
    done
    rm -rf probe-out/*
  done
  exit
fi
git worktree add -q ../train 8b8b08b4
build ../train nori-train
for n in 30 20 10; do percent $n; build ../head nori-$n; done
percent 20; unread 32; build ../head nori-20u
cp dist/nori-20 "$released"; ls -l dist
for binary in nori-train nori-30 nori-20 nori-10 nori-20u; do probe $binary followers 8; done
for case in import document idle secrets; do for binary in nori-30 nori-20; do probe $binary $case 4; done; done
probe nori-10 import 4; probe nori-train import 4
