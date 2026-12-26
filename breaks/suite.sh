set -uo pipefail
go vet ./internal/harnesscheck ./internal/providers/llm/wiretest ./internal/sandbox/executor || exit 1
go test -vet=off -race -count=1 ./internal/providers/llm/wiretest || exit 1
go test -vet=off -race -count=1 -timeout 900s -v -run "^(TestAQwen|TestAStoppedQwen|TestAnUnread|TestAfterQwens|TestAHeldQwen|TestAKeptQwen)" ./internal/sandbox/executor > ../suite.log 2>&1
S=$?
grep -a -- "^ *--- FAIL\|_test.go:\|^ok\|^FAIL\|panic\|DATA RACE" ../suite.log | cut -c1-500
grep -a "^ *--- PASS" ../suite.log | sed 's/.*PASS: //' | awk -F'(' '{print $NF, $0}' | sort -rn | head -20 | cut -c1-160
exit $S
