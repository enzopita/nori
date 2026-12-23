#!/bin/bash
# Temporary: compares the memory of several builds of nori on the computers of CI.
set -eu
mode=$1 here=$PWD
mkdir -p dist probe-out
flags=(-trimpath -ldflags=-s)
export CGO_ENABLED=0
put() { for f in scripts/zz-probe/$2-*.go.txt; do name=${f##*/$2-}; cp "$f" "$1/$3/${name%.txt}"; done; }
build() { go build -C "$1" "${flags[@]}" -o "$here/dist/$2" ./cmd/nori; }

git worktree add -q ../base d40d770b
git worktree add -q ../train d40d770b
xz -dc scripts/zz-probe/train.patch.xz | git -C ../train apply --binary -
git -C ../train add -A
build ../base nori-base
build . nori-fix
build ../train nori-train
cp internal/memory/*.go ../train/internal/memory/
build ../train nori-trainfix
sed -i 's/^const garbagePercent = 30$/const garbagePercent = 20/' ../train/internal/server/server.go
build ../train nori-trainfix20
sed -i 's/^\tmaxUnread = 64 << 10$/\tmaxUnread = 32 << 10/' ../train/internal/link/link.go
build ../train nori-trainfix20u
git -C ../train diff --stat
git -C ../train checkout -q internal/server internal/link
ls -l dist

put . test test
go test -tags probe -c -o dist/test.bin ./test
put ../train test test
sed -i 's/"secrets": startWithLargeSecrets,/"secrets": startWithLargeSecrets, "import": startAfterTheLargestImport,/' ../train/test/zz_probe_test.go
go test -C ../train -tags probe -c -o "$here/dist/test-train.bin" ./test

probe() { # binary case samples [signal]
  tests=test.bin; case $1 in *train*) tests=test-train.bin ;; esac
  dir=$here/test; case $1 in *train*) dir=$here/../train/test ;; esac
  (cd "$dir" && NORI_TEST_RELEASE=1 PROBE_BINARY="$here/dist/$1" PROBE_CASE=$2 PROBE_N=$3 PROBE_SIGNAL=${4:-} PROBE_OUT="$here/probe-out" \
    timeout 400 "$here/dist/$tests" -test.run '^TestProbe$' -test.parallel 4 2>&1 | grep -aE 'READING|PROBE|INSIDE|FAIL|panic|_test.go' | sed "s/^/$1 /") || true
}
# Go looks for the released binary there before a test can choose another one.
cp dist/nori-fix "dist/nori-linux-$(go env GOARCH)"; mkdir -p ../train/dist; cp dist/nori-fix "../train/dist/nori-linux-$(go env GOARCH)"

if [ "$mode" = inside ]; then
  source=$(go env GOROOT)/src/runtime/mgcscavenge.go
  cat "$source" scripts/zz-probe/dump.go.txt > /tmp/dump.go
  echo "{\"Replace\":{\"$source\":\"/tmp/dump.go\"}}" > /tmp/overlay.json
  flags=(-overlay /tmp/overlay.json -tags probe -trimpath "-ldflags=-s -checklinkname=0")
  for tree in base train; do put ../$tree memory internal/memory; put ../$tree store internal/store; done
  build ../base nori-inside-base
  build ../train nori-inside-trainfix
  probe nori-inside-base followers 4 1; probe nori-inside-trainfix followers 4 1
  probe nori-inside-base document 4 1; probe nori-inside-trainfix document 4 1
  rm -rf probe-out/*
  printf '#!/bin/sh\nGODEBUG=memprofilerate=1 exec %s "$@"\n' "$here/dist/nori-inside-trainfix" > dist/nori-train-profile; chmod +x dist/nori-train-profile
  for case in followers idle; do
    probe nori-train-profile $case 1 1 | cut -c1-400
    for f in probe-out/server-*.heap; do
      echo "=== $case $f"; go tool pprof -sample_index=inuse_space -top -nodecount=45 "$f" 2>/dev/null | cut -c1-170
      echo "=== cumulative"; go tool pprof -sample_index=inuse_space -top -cum -nodecount=70 "$f" 2>/dev/null | grep -v ' runtime\.' | cut -c1-170
    done
    rm -rf probe-out/*
  done
  exit
fi
for binary in nori-base nori-train nori-fix nori-trainfix nori-trainfix20 nori-trainfix20u; do probe $binary followers 8; done
for binary in nori-base nori-train nori-fix nori-trainfix nori-trainfix20; do probe $binary document 4; done
for binary in nori-base nori-train nori-trainfix; do probe $binary idle 4; probe $binary secrets 4; done
for binary in nori-train nori-trainfix; do probe $binary import 4; done
