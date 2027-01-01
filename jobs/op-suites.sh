set -u
date +%T; export GOTOOLCHAIN=auto GOFLAGS=; git clone -q --filter=blob:none https://github.com/crewlet/crewlet-operator /tmp/op && git -C /tmp/op checkout -q ddd484095cd74a8bfe54c197d4c138111803ac7a && git -C /tmp/op log -1 --format='%h %s' || exit 1
cd /tmp/op && make test CREWLET_VERSION=aeaf33e49ecb2e4ec59763a323b0f4931a619c67 > /tmp/suites.log 2>&1; echo "suites $?"
grep 'Crewlet engine' /tmp/suites.log | head -n 2
grep -E '^ *(---|FAIL|panic|ok|RED)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|DATA RACE|\[FAILED\]|\[FAIL\]|Ran [0-9]+ of|^(ok|FAIL)  '  /tmp/suites.log | grep -v '^ *--- PASS\|no test files' | cut -c1-900 | head -n 150; tail -n 15 /tmp/suites.log | cut -c1-300; date +%T
