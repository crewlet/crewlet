set -u
go test -race -count=1 -v -timeout 38m -run 'TestAnAgentNeedsWhatItsWorkRunsOn|TestACompanysSetupBringsABoxItsPrograms|TestWhatARunFindsIsAskedOnceAProbe|TestAMinimalSeatsBridgedToolsStayUnderBudget|TestABrokenSandboxCatalogueIsRefusedOnANodeWithoutOne|TestBuildableIsTheApplysBuildOverThisNodesChain|TestAnApplyRestoresTheBundleOnlyForARevisionItPublishes|TestANodeSaysWhatItsMachineIsWithout|TestWhatIsMissedForAMomentMovesNoAgent' ./internal/engine > /tmp/s.log 2>&1; X=$?
echo "exit $X"; grep -v 'logsink' /tmp/s.log | grep -E '^(ok|FAIL|--- FAIL)|^ +--- FAIL|_test\.go:[0-9]+: |DATA RACE|^panic|\.go:[0-9]+:[0-9]+: ' | cut -c1-700 | head -260
P=$(grep -c -- '^--- PASS' /tmp/s.log); echo "passed $P"; [ $X = 0 ] || [ "$P" -gt 0 ] || grep -v 'logsink' /tmp/s.log | tail -n 40 | cut -c1-500
grep -A 60 'WARNING: DATA RACE' /tmp/s.log | cut -c1-220 | sed 's/^/race| /' | head -190
exit $X
