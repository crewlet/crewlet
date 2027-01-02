#!/bin/bash
# gnu.sh: a mix of the package's tests, with the image's own coreutils and GNU's, switched by their links
set -u
TIMEFORMAT='user %U sys %S real %R'
grep -m1 'model name' /proc/cpuinfo
T=$RUNNER_TEMP/gnu; mkdir -p "$T"; export CREWLET_REQUIRE_PREREQUISITES=0
echo "BUILD $( { time go test -race -vet=off -c -o "$T/ex.test" ./internal/sandbox/executor > "$T/build" 2>&1; } 2>&1 )"; tail -3 "$T/build"
cd internal/sandbox/executor
MIX='^(?:TestAnOpenCodeRunOutsideTheHomeKeepsADatabaseOfItsOwn|TestAFileMadeAnewWhereALinkWasTakesNothingOutOfItsFile|TestARelayStartsOnTheTokenOfTheSessionItsBoxStarted|TestTheLoginLoopNeverWritesAnExportHoldingNoLogin|TestAPlacedChatIsForgottenOnlyOnceItIsGone|TestADeletedLinkIsMadeAgainAndSaid|TestWhoHeldACopyStaysWithWhatIsLeftOfIt|TestNoReadTakesWhatTheLoginProfilePrintsForItsAnswer|TestWhatARunWritesWhereItStartsIsInItsNextBox|TestAFailedScriptsExitTrapPutsTheHomeFileBack|TestAKimiSubAgentHoldsNoRunPastItsTurnCap|TestTheKimiDriverPrintsTheUpdateThatSaysWhatACallWasGiven|TestACodexBoxRestoresACarriedSessionItsReleaseReads|TestAnExtensionThatCannotComeCostsARunItselfAlone|TestAKimiStepsEndSaidLateCutsNoStepAfterIt|TestAnEditOfAFileHeldAsTheRunsOwnIsSaid|TestACollectionReadsAStreamPastTheCap|TestAGrokTurnWhoseFlushGaveUpExitsClean|TestASavesRoomIsItsDomainsLimitLessWhatTheKernelCannotReclaim|TestASubagentsConversationIsTheOneItsOwnLoadHands|TestACarriedPiSessionReadsBackAsItsTranscript|TestWhateverWorksBesideAnOpenCodeRunAsksItsModel|TestAKimiNoteAtIdleKeepsTheRunGoing|TestAStoreCountPastItsTimeIsNoCount|TestALiveReadingShowsARunningClaudeRun|TestADeliveredRefIsHandedOnAsTheAccountWroteIt|TestEveryRegisteredRunnerDeclaresItsPlanStore|TestAReadOfASessionsPlansIsATranscriptPagesSize|TestAClaudeRunThatPrintedNothingIsReadAsOne)$'
which() { ls -l /usr/bin/cat | sed 's/.* \/usr/\/usr/'; }
run() { # name, tests
  echo "RUN $1: $( { time timeout 260 "$T/ex.test" -test.count=1 -test.parallel 4 -test.run "$2" > "$T/$1" 2>&1; } 2>&1 ) $(tail -1 "$T/$1" | cut -c1-80) $(grep -c '^--- FAIL' "$T/$1") failed"
}
L='TestALinkBelowAMemoryDirectoryDeletesNothingBehindIt/claude'
which; run warm "$L"; run image-link "$L"; run image-mix "$MIX"
for f in /usr/bin/gnu*; do l=/usr/bin/${f#/usr/bin/gnu}; [ ! -L "$l" ] || echo "$l"; done > "$T/links"; echo "$(wc -l < "$T/links") links"
ls -l $(cat "$T/links") | sed 's/.* \/usr/\/usr/' > "$T/was"; awk '{print $3}' "$T/was" | sed 's/[^/]*$//' | sort | uniq -c
echo "SWITCH $( { time sudo bash -c 'while read -r l; do ln -sfn "gnu${l##*/}" "$l"; done < "$1"' _ "$T/links"; } 2>&1 )"
which; cat --version | head -1; dpkg -V coreutils-from-uutils 2>&1 | head -3; dpkg -L coreutils-from-uutils | grep -c /usr/bin/
run gnu-link "$L"; run gnu-mix "$MIX"
sudo bash -c 'while read -r l _ t; do gnuln -sfn "$t" "$l"; done < "$1"' _ "$T/was"; which; cat --version | head -1
run image-link2 "$L"; run image-mix2 "$MIX"
