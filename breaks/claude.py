"""runclaude.py: breaks Claude Code's hold on purpose; every break must turn its test red."""
import subprocess,sys,re,os,time
END=time.time()+float(os.environ.get('MUT_SECONDS','1e9'))
NH='./internal/notehelper/'; EN='./internal/engine/'; EX='./internal/sandbox/executor/'; SB='./internal/sandbox/'
S='internal/notehelper/claudehold.go'; K='internal/notehelper/claudehook.go'; X='internal/sandbox/executor/claudehold.go'; O='internal/sandbox/executor/shellsover.go'; C='internal/sandbox/executor/claudecode.go'
ASK='TestAClaudeRunIsAskedInItsStopHook'; JOB='TestAJobsEndLetsClaudeTellItsAgent'; BES='TestANoteBesideAJobsEndIsHandedToClaude'; END_='TestTheEndOfAClaudeRunIsMarkedForItsSubAgentsAlone'
ORD='TestAnOrdinaryClaudeRunsFinishWaitsForNobody'; OTH='TestTheStopsOtherHooksAnswerFirst'; BLK='TestAHookThatAlwaysBlocksEndsTheTurn'; LEN='TestALineOfAnyLengthIsStillAnAnswer'
STEP='TestAClaudeRunsStepsAreItsMainAgentsRequests'; WHOLE='TestAClaudeTakeStaysWhole'
HOOK='TestAClaudeRunThatAsksIsGivenAStopHookThatOutlastsItsHold'; GATE='TestABoxWhoseHookCannotAskStillStartsItsClaudeRun'; WELL='TestAClaudeRunEndedWithASubAgentAtWorkEndedWellOnlyByItsMark'
LEFT='TestAClaudeRunItsShellsHoldIsLeftToTheHookThatAsks'; WORDS='TestAClaudeTurnAHookEndedForGoodKeepsItsLastWords'; LIM='TestAnAgentAskedAboutAShellIsToldItsHarnessesLimit'; TOLDS='TestARunIsToldOfTheWorkItLeavesRunningOnlyWhereItIsListedTheChoice'
UNN='TestWorkTheStreamNeverNamedHoldsTheRun'; HOU='TestClaudesOwnHousekeepingHoldsNoRun'
BREAKS=[
('note-unwritten',K,'case word.Do == doNote && word.note.write(stdout, stderr), word.Do == doLet:','case word.Do == doLet:',NH,BES),
('say-unwritten',K,'writeBlock(stdout, "block", word.Say, 0)','writeBlock(io.Discard, "block", word.Say, 0)',NH,ASK),
('job-end-kept',S,'s.others(); ended || did.handed','s.others(); ended && false || did.handed',NH,JOB),
('unnamed-ended',S,'		if s.known[t.id()] && ','		if known, named := s.known[t.id()]; (known || !named) && ',NH,UNN),
('unnamed-unreported',S,'range s.unnamed(stop) {','range s.unnamed(nil) {',NH,UNN),
('unnamed-said-always',S,'unnamed > 0 && !said','unnamed > 0 && (!said || true)',NH,UNN),
('monitor-a-sub-agent',S,'t.Type == "monitor" && t.Command != "" || ','',NH,UNN),
('end-notice-unread',S,'			s.known[l.TaskID] = !l.Ambient\n','			_ = l.Ambient\n',NH,UNN),
('housekeeping-held',S,'if w.ID != "" && !t.Ambient {','if w.ID != "" {',NH,HOU),
('housekeeping-ended',S,'t.id() != "" && !t.Ambient','t.id() != ""',NH,HOU),
('end-unmarked',K,'w.Kind != "shell" })','w.Kind == "none" })',NH,END_),
('end-marked-for-shells',K,'w.Kind != "shell" })','w.Kind != "none" })',NH,END_),
('idle-waits',K,'	if idle && row < claudeBlocks {\n		return\n	}\n','',NH,ORD),
('others-not-waited',K,'	did := ask.others(ctx, f, s, turn, othersWait)\n','	did := ask.others(ctx, f, s, turn, 0)\n',NH,OTH),
('others-unbounded',K,'context.WithTimeout(ctx, bound)','context.WithTimeout(ctx, 1000*bound)',NH,OTH),
('others-late-answer',S,'s.others(); ended || did.handed || did.ended {','s.others(); ended || did.handed && false {',NH,OTH),
('others-unbeaten',K,'	if turn != nil {\n		turn()\n','	if turn != nil {\n',NH,OTH),
('blocks-uncounted',S,'				s.row++\n','',NH,BLK),
('blocks-own-counted',S,'handed && !claudeOwnHook(l.Stdout, l.Stderr)','handed',NH,BLK),
('blocks-one-more',K,'const claudeBlocks = 8','const claudeBlocks = 9',NH,BLK),
('blocks-never-reset',S,'			} else {\n				s.row = 0\n			}\n','			}\n',NH,BLK),
('long-line-unread',S,'		delete(s.started, string(id))\n		if bytes','		if bytes',NH,LEN),
('steps-of-a-sub-agent',S,'l.Type == "assistant" && l.Parent == nil','l.Type == "assistant"',NH,STEP),
('steps-a-block-each',S,'l.Message.ID == "" || l.Message.ID != s.request','true',NH,STEP),
('take-split',K,'	answer, err = takeText(ctx, cfg, boundary)\n','	answer, _, err = take(ctx, cfg, boundary)\n',NH,WHOLE),
('hook-short',X,'Timeout: hookHoldSeconds','Timeout: 600',EX,HOOK),
('hook-no-end',X,'hookHoldArgs(paths, true)','hookHoldArgs(paths, false)',EX,HOOK),
('hook-no-cap',X,'	words = append(words, hookCapArgs(req.Limits.MaxTurns)...)\n','',EX,HOOK),
('silent-uncounted',S,'	if s.told > s.blocks {\n		did.handed','	if false {\n		did.handed',NH,BLK+'|TestABlockWithNoEventsLetsClaudeGoOn'),
('silent-any-line',S,'l.Type == "user" && l.Parent == nil && l.tellsBlock()','l.Type == "user" && strings.Contains(string(raw), "Stop hook feedback:")',NH,'TestABlockWithNoEventsLetsClaudeGoOn'),
('silent-waited-for',K,'(did.foreign || silent) && ','(did.foreign || silent && false) && ',NH,BLK),
('own-word-unmarked',K,'		logger.Print("the agent was asked about the work it left running")\n','',NH,'TestAClaudeRunIsAskedInItsStopHook'),
('hook-line-counted','internal/sandbox/executor/claudestream.go','	if lineType(line) == "system" && strings.HasPrefix(windowField(line.Head, "subtype", false), "hook_") {\n		return\n	}\n','',EX,'TestAHooksOutputLeavesTheRunsAccountAlone'),
('told-to-end-timed','internal/sandbox/heldsilent.go','	if hold.Ended != "" {\n		delete(w.heard, run.TurnID)\n		return heardFrom{}, false\n	}\n','',SB,'TestARunToldToEndIsLeftItsLastTurn'),
('gate-no-floor',X,'if ! at %[2]s; then hw=','if ! at 2 1 0 %[2]s; then hw=',EX,GATE),
('gate-settings-unread',X,'elif [ -s %[5]s ]; then hw=$(cat %[5]s)','elif [ -s %[5]s.x ]; then hw=$(cat %[5]s)',EX,GATE),
('gate-no-events',X,' --include-hook-events\n',' \n',EX,GATE),
('gate-cap-over-larger',X,'-ge %[7]d ];; esac','-lt 0 ];; esac',EX,GATE),
('gate-shell-over-own',X,'[ -n "${BASH_MAX_TIMEOUT_MS+set}" ] || export','export',EX,GATE),
('143-with-no-mark',X,'	if ! %s || { [ "$code" = 143 ] && %s; }; then'.strip(),'if [ "$code" = 143 ] || ! %s || { [ "$code" = 143 ] && %s; }; then',EX,WELL),
('143-with-no-result',X,'END { exit !(done > asked) }','END { exit 0 }',EX,WELL),
('interrupted',X,'then kill -TERM "$harness"; else','then kill -INT "$harness"; else',EX,WELL),
('blind-to-the-marks',X,'} && ! claudeheld; }; }`','}; }; }`',EX,LEFT),
('held-for-good',X,'&& hn=$((${hn:-0} + 1)); }','; }',EX,LEFT),
('count-kept',X,'{ hn=0; false; }','{ false; }',EX,LEFT),
('words-left-out',O,"printf ',\"said\":'; cat %s","printf ',\"none\":'; cat %s",EX,WORDS),
('words-for-any',O,'said=; if %s; then said=1; fi','said=1; if %s; then said=1; fi',EX,WORDS),
('words-unread',C,'r.Result = looseString(w.Said)','_ = w.Said',EX,WORDS),
('limit-left-out','internal/engine/runhold.go','if shellLimit != "" && slices','if shellLimit == "none" && slices',EN,LIM),
('limit-for-any-work','internal/engine/runhold.go','return w.Kind == sandbox.WorkShell','return true',EN,LIM),
('limit-untold','internal/sandbox/hold.go','strings.TrimRight(" "+shellLimit, " ")','strings.TrimRight(" ", " ")',SB,TOLDS),
('limit-not-in-the-job','internal/sandbox/launch.go','ShellLimit: terms.ShellLimit, ','',SB,TOLDS),
]
def broken(s,old,new):
    if callable(old): return old(s)
    if s.count(old)!=1: return None
    return s.replace(old,new)
def run(names):
    bad=0; heavy=(SB,EN)
    for name,file,old,new,pkg,test in BREAKS:
        if names and names[0]=='heavy' and pkg not in heavy or names and names[0]=='light' and pkg in heavy: continue
        if names and names[0] not in ('heavy','light') and name not in names: continue
        if time.time()>END: print(f'MUTANT {name} NOT RUN (out of time)',flush=True); bad+=1; continue
        s=open(file).read(); t=broken(s,old,new)
        if t is None:
            print(f'MUTANT {name} NOT APPLIED ({s.count(old)} places)',flush=True); bad+=1; continue
        open(file,'w').write(t)
        try:
            r=subprocess.run(['go','test','-count=1','-vet=off','-timeout','90s','-run','^('+test+')$',pkg],capture_output=True,text=True)
        finally:
            open(file,'w').write(s)
        out=r.stdout+r.stderr
        kind='BUILD' if ('[build failed]' in out or 'setup failed' in out) else ('red' if r.returncode else 'GREEN (weak)')
        if 'no tests to run' in out: kind='NO TESTS'
        fails=sorted(set(re.findall(r'--- FAIL: (\S+)',out)))[:4]
        hung=' (hung)' if 'panic: test timed out' in out else ''
        print(f'MUTANT {name}: {kind}{hung} {" ".join(fails)} {out[:600] if kind=="BUILD" else ""}',flush=True)
        bad+=kind!='red'
    print(f'MUTANTS done, {bad} not red',flush=True)
if __name__=='__main__':
    if sys.argv[1:2]==['--check']:
        for name,file,old,new,*_ in BREAKS:
            s=open(file).read()
            if broken(s,old,new) in (None,s): print('NOT ONCE',name,'' if callable(old) else s.count(old))
        names=[t for *_,tests in BREAKS for t in tests.split('|')]
        have=subprocess.run(['git','grep','-h','-o','-E','func (Test|Fuzz)[A-Za-z0-9_]+'],capture_output=True,text=True).stdout.split()
        print('unknown tests:',sorted(set(names)-set(have)))
        print(len(BREAKS),'breaks looked up')
    else: run(sys.argv[1:])
