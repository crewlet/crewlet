set -u
date +%T; export GOTOOLCHAIN=auto GOFLAGS=; git clone -q --filter=blob:none https://github.com/crewlet/crewlet-operator /tmp/op && git -C /tmp/op checkout -q 76e30426f5be4df60b0f540377e547c1f7916058 && git -C /tmp/op log -1 --format='%h %s' || exit 1
cd /tmp/op && make test CREWLET_VERSION=924e524163db795ea974fb38dafd97a5349bf05d > /tmp/suites.log 2>&1; r=$?; echo "suites $r"
grep 'Crewlet engine' /tmp/suites.log | head -n 2
grep -E '^ *(---|FAIL|panic|ok|RED)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|DATA RACE|\[FAILED\]|\[FAIL\]|Ran [0-9]+ of|^(ok|FAIL)  '  /tmp/suites.log | grep -v '^ *--- PASS\|no test files' | cut -c1-900 | head -n 150; grep -o 'mirror_test.go:[0-9]*: [^ ]* [^ ,]*\|record digest "[0-9a-f]*"' /tmp/suites.log; tail -n 15 /tmp/suites.log | cut -c1-300; date +%T; exit $r
