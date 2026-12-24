"""runnote.py: breaks a note during a hold on purpose; every break must turn its test red."""
import subprocess,sys,re,os,time
END=time.time()+float(os.environ.get('MUT_SECONDS','1e9'))
NH='./internal/notehelper/'; MB='./internal/api/mcpbridge/'; EN='./internal/engine/'; EX='./internal/sandbox/executor/'
H='internal/notehelper/hookhold.go'; N='internal/notehelper/heldnote.go'; HO='internal/notehelper/hold.go'; ST='internal/api/mcpbridge/steer.go'; RS='internal/engine/runsteer.go'
SB=''
ONCE='TestANoteSentWhileTheHookHoldsReachesTheAgentAtOnce'; BOTH='TestANoteAndAJobsEndInOneMomentAreBothGiven'; CROSS='TestANoteThatCrossesTheRunsEndIsReadBeforeIt'
MARK='TestABeatToldTheRunIsOverKeepsItsMark'; WATCH='TestTheWatchForANoteOutlastsAFailureAndNeverSpins'; READ='TestWhetherANoteWaitsIsReadOffTheRoute'
CUT='TestANoteCutsAFailedReportsPauseShort'; NOROUTE='TestAHookWithNoNotesRouteHoldsAsBefore'
SPENT='TestARunWithNoStepLeftIsHandedNoNote'; TOLD='TestAHookIsToldWhetherANoteWaitsAndTakesNothing'; RELAY='TestShutdownLetsGoOfAPollItRelays'; DUE='TestWhetherANoteIsDueRecordsNothing'
BREAKS=[
('no-watch',H,'	stop := a.watchNotes(firing, cfg, left, src, h.pace, logger)\n','	stop := a.watchNotes(firing, takeConfig{}, left, src, h.pace, logger)\n',NH,ONCE),
('watch-ends-no-hold',N,'					src.fail(errNoteTaken)\n','',NH,ONCE),
('token-on-stdout',N,'io.WriteString(stderr, n.token','io.WriteString(stdout, n.token',NH,ONCE),
('grok-not-handed','internal/notehelper/grokhook.go','case word.Do == doNote && word.note.write(stdout, stderr):','case word.Do == doNote && false:',NH,ONCE),
('muse-not-handed','internal/notehelper/musehook.go','case word.Do == doNote && word.note.write(stdout, stderr):','case word.Do == doNote && false:',NH,ONCE),
('agy-not-handed','internal/notehelper/agyhook.go','case word.Do == doNote && word.note.write(stdout, stderr):','case word.Do == doNote && false:',NH,ONCE),
('grok-turn-unbeaten','internal/notehelper/grokhook.go','word.note.write(stdout, stderr):\n		ask.given(ctx, f, said, stderr)\n','word.note.write(stdout, stderr):\n',NH,ONCE),
('muse-turn-unbeaten','internal/notehelper/musehook.go','word.note.write(stdout, stderr):\n		ask.given(ctx, f, said, stderr)\n','word.note.write(stdout, stderr):\n',NH,ONCE),
('agy-turn-unbeaten','internal/notehelper/agyhook.go','word.note.write(stdout, stderr):\n		ask.given(ctx, f, said, stderr)\n','word.note.write(stdout, stderr):\n',NH,ONCE),
('note-dropped-for-the-word',H,'	case note.answer != "" && h.outlived() == nil:\n','	case note.answer != "" && word.Do != "say" && h.outlived() == nil:\n',NH,BOTH),
('no-take-at-the-end',H,'note.answer == "" && word.Do != "say" && h','note.answer == "" && word.Do == "" && h',NH,CROSS),
('end-marked-first',H,'	note := stop()\n','	note := stop()\n	if word.Do == "end" {\n		_ = markEnded(f, word.Why)\n	}\n',NH,CROSS),
('beat-drops-its-mark',H,'	for err == nil && !word.forgot && sleep(ctx, h.beat) {','	for err == nil && word.forgot && sleep(ctx, h.beat) {',NH,MARK),
('beat-outlives-its-run',H,'	for err == nil && !word.forgot && sleep(ctx, h.beat) {','	for err == nil && (word.forgot || !word.forgot) && sleep(ctx, h.beat) {',NH,MARK),
('failure-ends-the-watch',N,"					said = true\n				}\n","					said = true\n				}\n				return\n",NH,WATCH),
('no-pause',N,'			if !sleep(polling, failed) {\n','			if !sleep(polling, failed/failed) {\n',NH,WATCH),
('refusal-ends-the-watch',N,'			case err != nil:\n				if !said {','			case errors.Is(err, errRefused):\n				return\n			case err != nil:\n				if !said {',NH,WATCH),
('refusal-ends-the-hold',N,'			case err != nil:\n				if !said {','			case errors.Is(err, errRefused):\n				src.fail(err)\n				return\n			case err != nil:\n				if !said {',NH,WATCH),
('cap-unasked-while-held',N,'cfg.Endpoint == "" || stepsSpent(ctx, left)','cfg.Endpoint == ""',NH,SPENT),
('cap-unasked-at-the-stop-muse','internal/notehelper/musehook.go','(boundary != boundaryFinish || !stepsSpent(took, left))','true',NH,SPENT),
('cap-unasked-at-the-stop-agy','internal/notehelper/agyhook.go','(boundary != boundaryFinish || !stepsSpent(ctx, left))','true',NH,SPENT),
('cap-unasked-at-the-stop-grok','internal/notehelper/grokhook.go','(!finish || !stepsSpent(took, left))','true',NH,SPENT),
('unknown-is-spent',N,'return err == nil && n != nil && *n < 1','return err != nil || n == nil || *n < 1',NH,SPENT),
('no-word-is-no',N,'json.Unmarshal(body, &answer) != nil || answer.Waiting == nil {\n','json.Unmarshal(body, &answer) != nil {\n		return false, err\n	}\n	if answer.Waiting == nil {\n		return false, nil\n	}\n	if false {\n',NH,READ),
('pause-uncut',HO,'pause(ctx, src.over, cmp.Or','pause(ctx, nil, cmp.Or',NH,CUT),
('watch-with-no-route',N,'cfg.Notes == "" || cfg.Endpoint == ""','cfg.Endpoint == ""',NH,NOROUTE),
('not-held',ST,'		due = due && fence(opened.session) == nil\n		return due, changed\n','		due = due && fence(opened.session) == nil\n		return true, changed\n',MB,TOLD),
('takes-it',ST,'		due, changed = inbox.Due(ctx)\n','		due, changed = inbox.Due(ctx)\n		inbox.Take(ctx, SteerEventFinish, nil)\n',MB,TOLD),
('past-closed-tools',ST,'		due = due && fence(opened.session) == nil\n','',MB,TOLD),
('no-poll-to-relay',ST,'(verb == "notes" || verb == "waiting")','verb == "notes"',MB,RELAY),
('due-stays',RS,'len(i.servable(ctx, launch, atFinish(forJob(opened, launch)), cancelled, unanswered)) > 0','len(atFinish(forJob(opened, launch))) > 0 && len(cancelled)+len(unanswered) >= 0',EN,DUE),
('due-when-closed',RS,'	if launch == "" {\n		return false, closedChan\n	}\n	view, opened, changed := watch.snapshot()\n','	if launch == "" {\n		return true, closedChan\n	}\n	view, opened, changed := watch.snapshot()\n',EN,DUE),
('no-route-in-the-config','internal/sandbox/executor/hooktake.go','		take.Notes = steer.URL\n','',EX,'TestARealBoxsNotesReachTheBridgesRoute'),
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
