"""runspent.py: breaks the watch on a harness's own log on purpose; every break must turn its test red."""
import subprocess,sys,re,os,time
END=time.time()+float(os.environ.get('MUT_SECONDS','1e9'))
HA='./internal/providers/llm/harness/'; PR='./internal/providers/llm/harness/harnessprofile/'; SB=EN=''
L='internal/providers/llm/harness/spentlog.go'; X='internal/providers/llm/harness/exec.go'; H='internal/providers/llm/harness/harness.go'; T='internal/providers/llm/harness/toolcompletion.go'
P='internal/providers/llm/harness/harnessprofile/profile.go'; C='internal/providers/llm/harness/harnessprofile/profiles.go'
DAY='TestASpentDayInTheHarnesssLogEndsTheCall'; OTHER='TestALogInOtherWordsLeavesTheCallToItsTimeout'; OWN='TestOnlyTheHarnesssOwnRefusalSaysThePlanIsSpent'; ONCE='TestARunIsEndedByItsOwnLogOnce'
REF='TestALimitLogThatCannotBeHeldToTheHarnesssWordIsRefused'; SHARE='TestALimitLogIsNotSharedBetweenEntries'
BREAKS=[
('any-line',L,'if !l.refusal.MatchString(line) {','if false {',HA,OWN+'|'+OTHER),
('any-refusal',L,'if strings.Contains(line, m.Sentinel) {','if m.Sentinel != "" {',HA,OWN),
('one-log-for-all',L,'filepath.Join(dir, limitLogName)','filepath.Join(filepath.Dir(dir), limitLogName)',HA,ONCE),
('stops-each-time',L,'if l.says(s) && line.CompareAndSwap(nil, &s) {','if l.says(s) {\n\t\t\tline.Store(&s)',HA,ONCE),
('flag-unsaid',H,'in.args = append(in.args, logArgs...)','_ = logArgs',HA,DAY),
('watch-ends-nothing',X,'in.spent.follow(func() { cancel(errPlanSpent) })','in.spent.follow(func() {})',HA,DAY),
('line-unkept',X,'if !waited && errors.Is(cause, errPlanSpent) {','if waited && errors.Is(cause, errPlanSpent) {',HA,DAY),
('text-asks-the-exit',H,'if hit, ok := p.spentPlan(res.spentLine); ok {','if hit, ok := p.spentPlan(""); ok {',HA,DAY),
('tools-ask-the-exit',T,'if hit, ok := p.spentPlan(res.spentLine); ok {','if hit, ok := p.spentPlan(""); ok {',HA,DAY),
('no-file-allowed',P,'if !hasPlaceholder(l.Args, "{log_file}") {','if false {',PR,REF),
('bad-expression-allowed',P,'if _, err := regexp.Compile(l.Refusal); err != nil {','if _, err := regexp.Compile(l.Refusal); err != nil && false {',PR,REF),
('unanchored-allowed',P,'} else if !strings.HasPrefix(l.Refusal, "^") {','} else if false {',PR,REF),
('no-marker-allowed',P,'if len(p.LimitMarkers) == 0 || p.EffectiveMarkerScope() == MarkerScopeEvents {','if false {',PR,REF),
('args-shared',C,'Args: slices.Clone(p.LimitLog.Args)','Args: p.LimitLog.Args',PR,SHARE),
('log-shared',C,'out.LimitLog = &LimitLog{Args: slices.Clone(p.LimitLog.Args), Refusal: p.LimitLog.Refusal}','out.LimitLog = p.LimitLog',PR,SHARE),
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
