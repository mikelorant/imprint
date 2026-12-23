#!/usr/bin/env bash
# Records the spike's footprint on the weight package: binary sizes for the
# target platforms, then process wall time, render duration and peak memory on
# this Mac. Run through `task measure`.
#
# "Cold" means a new process. The OS file cache stays warm: dropping it needs
# root. The first run of a freshly built binary, which macOS also has to
# verify, is reported on its own.
set -euo pipefail

out=${1:?usage: measure.sh OUTPUT_DIR}
tags=${TAGS:-webengine_nonet}
runs=${RUNS:-10}
export CGO_ENABLED=0

if [[ $(uname -s) != Darwin ]]; then
  echo "measure.sh: timings need macOS /usr/bin/time -l" >&2
  exit 1
fi
mkdir -p "$out"

# median prints the middle of the numbers on stdin, with their range.
median() {
  sort -n | awk '{ v[NR] = $1 }
    END {
      m = NR % 2 ? v[(NR + 1) / 2] : (v[NR / 2] + v[NR / 2 + 1]) / 2
      printf "median %.1f (min %.1f, max %.1f, n=%d)", m, v[1], v[NR], NR
    }'
}

# wall_ms prints the wall time of a command in milliseconds, whatever it exits.
wall_ms() {
  perl -MTime::HiRes=time -e '
    open(my $saved, ">&", \*STDOUT) or die;
    open(STDOUT, ">", "/dev/null") or die;
    open(STDERR, ">", "/dev/null") or die;
    my $start = time;
    system(@ARGV);
    printf $saved "%.3f\n", (time - $start) * 1000;
  ' -- "$@"
}

echo "== binary sizes (bytes)"
for target in linux/amd64 linux/arm64 darwin/arm64; do
  bin="$out/spike-${target/\//-}"
  GOOS=${target%/*} GOARCH=${target#*/} go build -tags "$tags" -o "$bin" ./cmd/spike
  GOOS=${target%/*} GOARCH=${target#*/} go build -tags "$tags" -trimpath \
    -ldflags='-s -w' -o "$bin-stripped" ./cmd/spike
  echo "$target default=$(wc -c <"$bin" | tr -d ' ') stripped=$(wc -c <"$bin-stripped" | tr -d ' ')"
done

bin="$out/spike-darwin-arm64"
if [[ $(uname -m) != arm64 ]]; then
  echo "measure.sh: timings expect an arm64 Mac" >&2
  exit 1
fi
render=("$bin" -dir examples/weight -data examples/weight/fixtures/input.json
  -generated-at 2026-12-23T14:00:00+11:00 -timezone Australia/Sydney
  -out "$out/weight.png")

# A copy under a new name has not been run or verified before.
fresh="$out/spike-first-run"
rm -f "$fresh"
cp "$bin" "$fresh"
echo "== first run of a new binary, whole render (ms)"
wall_ms "$fresh" "${render[@]:1}"

wall_ms "$bin" -h >/dev/null # get this binary's own first run out of the way

echo "== process start only, no render: -h (ms)"
for ((i = 0; i < runs; i++)); do wall_ms "$bin" -h; done | median
echo

echo "== cold process: start, render, encode, write (ms)"
for ((i = 0; i < runs; i++)); do wall_ms "${render[@]}"; done | median
echo
cmp "$out/weight.png" examples/weight/fixtures/expected.png &&
  echo "output matches the golden image"

echo "== peak RSS of that process (MiB)"
for ((i = 0; i < runs; i++)); do
  /usr/bin/time -l "${render[@]}" 2>&1 >/dev/null |
    awk '/maximum resident set size/ { print $1 / 1048576 }'
done | median
echo

# Each count is one render in the same process, so later ones may reuse caches.
echo "== render only, in process (ms)"
go test -tags "$tags" -run '^$' -bench '^BenchmarkWeightRender$' -benchtime 1x \
  -count "$runs" ./cmd/spike |
  awk '/^BenchmarkWeightRender/ { print $3 / 1e6 }' | median
echo
