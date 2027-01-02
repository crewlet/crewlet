#!/bin/bash
# flags.sh compile|race: what one package's tests cost to compile and to run, under other flags, on one machine
export LC_ALL=C
pkg=github.com/crewlet/crewlet/internal/engine; dir=./internal/engine
T=$RUNNER_TEMP/flags; mkdir -p "$T"; tests=$(cat "$RUNNER_TEMP/rig/tests.txt")
grep -m1 'model name' /proc/cpuinfo; free -g | sed -n 2p
TIMEFORMAT='user %U sys %S real %R'
build() { # name, env, flags...
  n=$1 e=$2; shift 2
  echo "::group::build $n"; echo "BUILD $n: $( { time env $e go test -race -c -o "$T/$n.test" "$@" $dir > "$T/$n.log" 2>&1; } 2>&1 ) size $(stat -c %s "$T/$n.test" 2>/dev/null)"; tail -3 "$T/$n.log"; echo "::endgroup::"
}
run() { # name
  ( cd internal/engine && echo "RUN $1: $( { time CREWLET_REQUIRE_PREREQUISITES=0 timeout 400 "$T/$1.test" -test.count=1 -test.timeout 380s -test.run "$tests" > "$T/$1.out" 2>&1; } 2>&1 ) $(tail -1 "$T/$1.out")" )
}
case $1 in
compile)
  build plain '' "-gcflags=$pkg=-c=4"
  build noinline '' "-gcflags=$pkg=-l"
  build noopt '' "-gcflags=$pkg=-N"
  build neither '' "-gcflags=$pkg=-N -l"
  for i in 1 2; do for n in plain noinline noopt neither; do run $n; done; done;;
race)
  build plain '' "-gcflags=$pkg=-c=4"
  build v3 GOAMD64=v3
  build std '' -gcflags=std=-d=checkptr=0
  for i in 1 2 3; do for n in plain v3 std; do run $n; done; done;;
esac
