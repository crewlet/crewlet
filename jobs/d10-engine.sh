set -u
go test -race -count=1 -v -timeout 38m -run 'AnAgentWaitsForANodeWithItsHarness|AnAgentNeeds|ACompanysSetup|TheSeatsOfTheCompanyInForce|ANodeSaysWhat|WhatIsMissed|NoAgentIsTaken|AProgramIsFound|WhatARunFinds|AgentsThatNoNodeCanRun|AMissingSignIn|AMachineOutsideTheCluster|WhatRemovingANodeComesTo|AFleetsSightKnows|WhereElseAnAgentMayRun|AnApplyAsksForPlacement|ThePresenceLeaseAtItsWorst' ./internal/engine > /tmp/s.log 2>&1; X=$?
echo "exit $X"; grep -v 'logsink' /tmp/s.log | grep -E '^(ok|FAIL|--- FAIL)|^ +--- FAIL|_test\.go:[0-9]+: |DATA RACE|^panic|\.go:[0-9]+:[0-9]+: ' | cut -c1-700 | head -260
echo "passed $(grep -c -- '^--- PASS' /tmp/s.log)"
grep -A 60 'WARNING: DATA RACE' /tmp/s.log | cut -c1-220 | sed 's/^/race| /' | head -190
exit $X
