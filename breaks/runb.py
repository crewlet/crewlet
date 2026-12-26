"""runlogins.py: breaks the ownership of boxes on purpose."""
import subprocess,sys,re,os,time
END=time.time()+float(os.environ.get('MUT_SECONDS','1e9'))
def broken(s,old,new):
    if callable(old): return old(s)
    return s.replace(old,new) if s.count(old)==1 else None
def moved(*pairs):
    def f(s):
        for a,b in pairs:
            if s.count(a)!=1: return None
            s=s.replace(a,b)
        return s
    return f
E='./internal/engine/'; T='./internal/estate/'; I='./internal/iamdomain/'; L='./internal/statelog/'
SE='internal/estate/session.go'; SN='internal/estate/seen.go'; RT='internal/estate/router.go'; SV='internal/estate/server.go'
OD='internal/estate/ops_domains.go'; OP='internal/estate/opening.go'; TH='internal/iamdomain/through.go'; BA='internal/statelog/barrier.go'
CO='internal/engine/objects.go'; ER='internal/engine/router.go'
heavy=set()
O='internal/iamdomain/ownwrites.go'; D='internal/iamdomain/decide.go'; RD='internal/iamdomain/read.go'; TO='internal/api/authapi/totp.go'; PA='internal/api/authapi/password.go'; A='./internal/api/authapi/'
OWN='TestWhatSomebodyChangesOfTheirOwnProofReplacesWhatItNames'; RETRY='TestAnEnrolmentNeverRewritesSomebodyWhoExists'; ISSUE='TestAnIssueRetriedUnderItsKeyAnswersTheInvitationItIssued'
CG='internal/estate/changing.go'; PC='internal/engine/peoplechanges.go'; CE='internal/engine/callerends.go'; DE='internal/iamdomain/decide.go'; PP='internal/api/iamapi/people.go'
IA='./internal/api/iamapi/'
CROSS='TestAChangeToPeopleCrossesWithWhoAsksForIt'; EACH='TestEachChangeIsJudgedOnTheRowsItIsMadeOn'; NOBODY='TestACopyOutOfServiceChangesNobodyItself'
HOLDS='TestAccessGivenElsewhereIsWhatTheDirectoryHolds'; LOST='TestALinkWhoseAnswerWasLostIsShownToTheSameAsk'; TWICE='TestWhatTwoServersGiveAtOnceIsGivenOnce'
BACK='TestWhoIsLetBackInIsServedHere'; REACT='TestAReactivationMadeElsewhereHoldsHere'; WHOLE='TestAnEditWithAStepNobodyElseMakesIsRefusedWhole'
def unjudged(fn,was):
    # the change made as the author, judged by nothing
    def f(s):
        i=s.find('func (c peopleChanges) '+fn+'(')
        if i<0: return None
        j=s.index('\n}\n',i); b=s[i:j]
        k=b.replace(was,'w, err := c.writer, error(nil)')
        return None if k==b else s[:i]+k+s[j:]
    return f
DW='w, err := c.as(ctx, by, gesture{action: authz.ActionDirectoryWrite}, nil)'; SW='w, err := c.as(ctx, by, gesture{action: authz.ActionSignInWrite}, nil)'
TAKEN='TestAPermissionTakenAwayElsewhereIsNotUsedHere'
BREAKS=[
('b-react-unjudged',PC,unjudged('Reactivate',DW),None,E,EACH),
('b-grants-unjudged',PC,unjudged('SetGrants',DW),None,E,EACH),
('b-reset-unjudged',PC,unjudged('ResetSecondFactor',SW),None,E,EACH),
('b-invite-unjudged',PC,unjudged('Invite',SW),None,E,EACH),
('b-create-unjudged',PC,unjudged('CreatePerson',SW),None,E,EACH),
('b-another-method',CG,'"identity.reactivate", PeopleChanger.Reactivate)','"identity.reactivate", PeopleChanger.Suspend)',T,CROSS),
('b-unread-unobserved',CG,'		x.r.Observe(unread.Result.Position)\n','',T,'TestALinkNotReadBackYetIsReadWhereItLanded'),
('b-invite-unconferred',DE,'	if err := w.mayAdminister(OpInvite); err != nil {\n		return InvitedSealed{}, err\n	}\n	if err := w.MayConfer(nil, in.Grants); err != nil {\n		return InvitedSealed{}, err\n	}\n','',I,'TestWhatIsSealedIsJudgedAgainWhereItIsDecided'),
('b-create-unconferred',DE,'	if err := w.mayAdminister(OpEnrol); err != nil {\n		return CreatedSealed{}, err\n	}\n	if err := w.MayConfer(nil, in.Grants); err != nil {\n		return CreatedSealed{}, err\n	}\n','',I,'TestWhatIsSealedIsJudgedAgainWhereItIsDecided'),
('b-own-writer-invite',PC,'	case !w.out(ctx):\n		return w.Writer.Invite(ctx, in)','	case !w.out(ctx) || in.Link == nil && !in.Unclaimed:\n		return w.Writer.Invite(ctx, in)',E,NOBODY),
('b-own-writer-create',PC,'	case !w.out(ctx):\n		return w.Writer.Create(ctx, in)','	case !w.out(ctx) || in.Kind == iam.KindPerson:\n		return w.Writer.Create(ctx, in)',E,NOBODY),
('b-name-sent',PC,'	case in.Name != nil:\n','	case false:\n',E,NOBODY),
('b-machine-sent',PC,'	case in.Kind != iam.KindPerson:\n		return iamdomain.Created{}, iamdomain.ErrOwnCopyNeeded\n','',E,NOBODY),
('b-minted-link-sent',PC,'	case in.Link != nil || in.Unclaimed:\n','	case in.Unclaimed:\n',E,NOBODY),
('b-retired-sent',PC,'	case iam.StageActive:\n','	case iam.StageActive, iam.StageRetired:\n',E,NOBODY),
('b-page-may-go-back',PC,'	w.engine.peopleShown.saw(w.on(result.Position))\n','',E,HOLDS),
('b-secret-beside-unknown',DE,'	if i.ID != "" {\n		issued.Secret = secret\n	}\n','	issued.Secret = secret\n',E,LOST),
('b-link-beside-unknown',DE,'	if link != nil && !c.LinkExpiresAt.IsZero() {','	if link != nil {',E,LOST),
('b-address-in-clear',DE,'EmailBlind: blind, EmailSealed: sealed, Verifier: verifier,','EmailBlind: blind, EmailSealed: sealed[:0] + in.Email, Verifier: verifier,',E,HOLDS),
('b-secret-crosses',DE,'Verifier: verifier,\n		Minted:','Verifier: verifier[:0] + secret,\n		Minted:',E,HOLDS),
('b-not-taken-back',PC,'		w.engine.endedThrough.back(person, w.on(ended.Result.Position))\n','',E,REACT),
('b-gone-for-good',CE,'	if held.stood.At.Packed() > to.stood.At.Packed() {\n		to.gone, to.stood = held.gone, held.stood\n	}\n','	to.gone = to.gone || held.gone\n',E,BACK),
('b-last-told-stands',CE,'	if held.stood.At.Packed() > to.stood.At.Packed() {\n','	if held.stood.At.Packed() > to.stood.At.Packed() && to.stood.At.IsZero() {\n',E,BACK),
('b-no-log-read',CE,'e.gone && !reached.Covers(e.stood)','e.gone && reached.At.Packed() < e.stood.At.Packed()',E,BACK),
('b-out-never-dropped',CE,'e.gone && !reached.Covers(e.stood)','e.gone',E,BACK),
('b-out-forgotten',CE,'			view.people[person] = e\n		}\n		return view\n','			view.people[person] = e\n		}\n		t.held = view\n		return view\n',E,BACK),
('p-asked-at-the-furthest',CE,'reached.Covers(e.stood)','reached.Covers(iamdomain.Through{At: e.at, KeyedTo: e.stood.KeyedTo})',E,BACK),
('p-as-told',CE,'slices.Insert(made, i, grantsMade{edit: edit, at: at})','append(made[:len(made):len(made)], grantsMade{edit: edit, at: at})\n	_ = i',E,TAKEN),
('p-uncut',CE,'	had := iam.Expand(held)\n	return slices.DeleteFunc(slices.Clone(left), func(g iam.Grant) bool { return !slices.Contains(had, g) })\n','	return left\n',E,TAKEN),
('p-cut-unexpanded',CE,'had := iam.Expand(held)','had := held',E,TAKEN),
('p-log-unread',CE,'editsPast(view.edits, reached.Covers)','editsPast(view.edits, func(at iamdomain.Through) bool { return reached.At.Packed() >= at.At.Packed() })',E,TAKEN),
('p-never-dropped-out',CE,'maps.Clone(view.people), editsPast(view.edits, reached.Covers)','maps.Clone(view.people), view.edits',E,TAKEN),
('p-never-dropped-in',CE,'editsPast(t.held.edits, func(at iamdomain.Through) bool { return holds(at.At) })','t.held.edits',E,TAKEN),
('p-session-left-out',CE,'	facts.Person.Grants = v.granted(person, facts.Person.Grants)\n','',E,TAKEN),
('p-token-left-out',CE,'	row.Owner.Grants = v.granted(row.Owner.ID, row.Owner.Grants)\n','',E,TAKEN),
('p-login-left-out',CE,'	row.Grants = v.granted(row.ID, row.Grants)\n','',E,TAKEN),
('p-seat-left-out',CE,'	held.Grants = v.granted(held.Person, held.Grants)\n','',E,TAKEN),
('p-edit-not-held',PC,'		w.engine.endedThrough.granted(in.PersonID, in.Grants, w.on(ended.Result.Position))\n','',E,'TestAReactivationMadeElsewhereHoldsHere'),
('b-login-named-not-moved',PP,'b.Login != nil && *b.Login != held.Login','b.Login != nil',IA,WHOLE),
('b-seat-let-through',PP,' || b.Seat != nil && *b.Seat != held.Seat','',IA,WHOLE),
('b-name-let-through',PP,'	return b.Name != nil || b.Login','	return b.Login',IA,WHOLE),
('b-any-stage',PP,' ||\n		b.Stage != nil && *b.Stage != iam.StageSuspended && *b.Stage != iam.StageActive','',IA,WHOLE),
]
def run(names):
    bad=0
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
