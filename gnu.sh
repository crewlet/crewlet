#!/bin/bash
# gnu.sh: part of one test, with the image's own coreutils, GNU's, and GNU's under a plain locale, on one machine
set -u
TIMEFORMAT='user %U sys %S real %R'
grep -m1 'model name' /proc/cpuinfo; uname -r; echo "LANG=${LANG-unset} LC_ALL=${LC_ALL-unset}"
T=$RUNNER_TEMP/gnu; mkdir -p "$T"
echo "BUILD $( { time go test -race -vet=off -c -o "$T/ex.test" ./internal/sandbox/executor > "$T/build" 2>&1; } 2>&1 )"; tail -3 "$T/build"
cd internal/sandbox/executor
which() { ls -l /usr/bin/cat | sed 's/.* \/usr/\/usr/'; cat --version | head -1; }
run() { # name, then env
  n=$1; shift
  echo "RUN $n: $( { time env "$@" timeout 200 "$T/ex.test" -test.count=1 -test.parallel 4 -test.run 'TestALinkBelowAMemoryDirectoryDeletesNothingBehindIt/claude' > "$T/$n" 2>&1; } 2>&1 ) $(tail -1 "$T/$n")"
}
starts() { echo "STARTS $1: $( { time env "${@:2}" bash -c 'for i in {1..1000}; do /usr/bin/cat /dev/null; done'; } 2>&1 )"; }
which; starts image A=1; run warm A=1; run image1 A=1
echo "SWITCH $( { time sudo apt-get install -y --allow-remove-essential coreutils-from-gnu coreutils-from-uutils- > "$T/apt" 2>&1; } 2>&1 )"; tail -12 "$T/apt"
which; starts gnu A=1; starts plain LANG=C LC_CTYPE=C.UTF-8
run gnu1 A=1; run plain1 LANG=C LC_CTYPE=C.UTF-8; run gnu2 A=1; run plain2 LANG=C LC_CTYPE=C.UTF-8
echo "BACK $( { time sudo apt-get install -y --allow-remove-essential coreutils-from-uutils coreutils-from-gnu- > "$T/apt" 2>&1; } 2>&1 )"
which; run image2 A=1
