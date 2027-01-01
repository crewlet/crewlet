set -u
date +%T; export GOTOOLCHAIN=auto GOFLAGS=; git clone -q --filter=blob:none https://github.com/crewlet/crewlet-operator /tmp/op && git -C /tmp/op checkout -q 4219e2125b7ea8c63e2fb61852e17e5993720e9e && git -C /tmp/op log -1 --format='%h %s' || exit 1
cd /tmp/op && make test CREWLET_VERSION=3da003a075136c08164ec6ac56286c6b31d06e4c > /tmp/suites.log 2>&1; r=$?; echo "suites $r"
grep 'Crewlet engine' /tmp/suites.log | head -n 2
grep -E '^ *(---|FAIL|panic|ok|RED)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|DATA RACE|\[FAILED\]|\[FAIL\]|Ran [0-9]+ of|^(ok|FAIL)  '  /tmp/suites.log | grep -v '^ *--- PASS\|no test files' | cut -c1-900 | head -n 150; tail -n 15 /tmp/suites.log | cut -c1-300; date +%T; exit $r
