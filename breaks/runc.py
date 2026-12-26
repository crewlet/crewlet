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
OC='internal/engine/ownchanges.go'; EO='internal/estate/ownchanges.go'; LI='internal/api/auth/lineage.go'; IS='internal/api/authapi/issuer.go'; LO='internal/api/authapi/login.go'; RO='internal/api/authapi/routes.go'
MINE='TestSomebodysOwnChangesAreJudgedOnTheRowsTheyAreMadeOn'; ENROLS='TestASessionThatMayOnlyEnrolMakesOneChange'; LINK='TestALinkIsJudgedOnTheStepUpItsPersonSetOutWith'
ENDS='TestAPasswordChangedElsewhereEndsTheirOtherSessionsHere'; TOKEN='TestATokenIsMadeElsewhereForItsOwnerAlone'
GOES='TestOnesOwnAccountIsChangedElsewhere'; SAID='TestAnOwnChangeRefusedElsewhereIsAnsweredAsHere'; LANDED='TestAnOwnChangeThatLandedIsNotToTryAgain'; CLEAR='TestNothingOfAnOwnChangeCrossesInTheClear'
PROOFS='TestASessionOpensForAnotherNodeOnThreeProofsAlone'; CONF='TestAnIssuersSessionIsConfirmedElsewhere'; FIRST='TestAFirstFactorEnrolledElsewhereOpensAWholeSession'; GONE='TestASessionSignedOutBeforeItIsReplacedIsReplacedByNothing'
def within(fn,old,new):
    def f(s):
        i=s.find(fn)
        if i<0: return None
        j=s.index('\n}\n',i); b=s[i:j]
        return None if b.count(old)!=1 else s[:i]+b.replace(old,new)+s[j:]
    return f
BREAKS=[
('c-anybodys',OC,'if p.Kind != iam.KindPerson || p.ID.String() != person {','if p.Kind != iam.KindPerson {',None,E,MINE),
('c-password-asks-a-step-up',OC,', proves: true}','}',None,E,MINE),
('c-codes-ask-none',OC,within('func (c peopleChanges) ReplaceRecoveryCodes','ActionCredentialProof}','ActionCredentialProof, proves: true}'),None,None,E,MINE),
('c-link-asks-none',OC,within('func (c peopleChanges) LinkIssuer','ActionCredentialProof}','ActionCredentialProof, proves: true}'),None,None,E,MINE),
('c-unjudged-in-the-record',OC,'return c.writer.For(author).Judged(c.rows, judge), nil','_ = judge\n\treturn c.writer.For(author), nil',None,E,'TestAnOwnChangeIsJudgedInItsRecord'),
('c-link-on-return',OC,'	by.StepUp += in.Began.Age(c.fleet)\n','',None,E,LINK),
('c-enrols-by-the-askers-word',OC,'in.FirstFactor = in.FirstFactor || held.Session.EnrolmentOnly','_ = held',None,E,ENROLS),
('c-enrols-everything',LI,'v.Session.EnrolmentOnly && !l.enrolling','false',None,E,ENROLS),
('c-enrols-nothing',LI,'v.Session.EnrolmentOnly && !l.enrolling','v.Session.EnrolmentOnly',None,E,ENROLS),
('c-password-not-held',OC,'		o.pages.engine.revokedThrough(in.PersonID, ended)\n','',None,E,ENDS),
('c-token-for-anybody',OC,'	case w.caller.Kind != iam.KindPerson || w.caller.ID.String() != in.PersonID:\n		return iamdomain.TokenMinted{}, iamdomain.ErrOwnCopyNeeded\n','',None,E,TOKEN),
('c-token-here',OC,'	case !w.out(ctx):\n','	case true:\n',None,E,TOKEN),
('c-password-here',PA,'s.account(who.Elsewhere, principal).ChangeOwnPassword','s.account(false, principal).ChangeOwnPassword',None,A,GOES),
('c-enrolment-here',TO,'s.account(elsewhere, principal).EnrolAuthenticator','s.account(false, principal).EnrolAuthenticator',None,A,GOES),
('c-codes-here',TO,'s.account(s.outOfService(r.Context()), principal)','s.account(false, principal)',None,A,GOES),
('c-link-here',IS,'s.account(s.outOfService(r.Context()), who)','s.account(false, who)',None,A,GOES),
('c-link-without-when',IS,'Began: f.Began, ','',None,A,GOES),
('c-new-session-here',PA,'because: ownPasswordChanged, elsewhere: who.Elsewhere,','because: ownPasswordChanged,',None,A,GOES),
('c-new-session-on-old-rows',PA,'		how.after = changed.Position\n','',None,A,GOES),
('c-refusal-as-a-failure',LO,'	if !errors.As(err, &there) {\n','	if true || !errors.As(err, &there) {\n',None,A,SAID),
('c-cookie-kept',LO,within('func (s *Service) refusedThere','		s.clearSession(w)\n',''),None,None,A,SAID),
('c-newer-is-final',LO,'	case there.Newer:\n','	case there.Newer && !there.Over:\n',None,A,SAID),
('c-link-refused-unnamed',IS,'			nav.refuse(outcomeFlightLost)\n		}\n		return\n','		}\n		return\n',None,A,SAID),
('c-password-try-again',PA,'	default:\n		s.signedOutByChange(w, adm)\n','	default:\n		aside.replay(w)\n',None,A,LANDED),
('c-factor-try-again',TO,'	default:\n		signInWithFactor(w)\n','	default:\n		aside.replay(w)\n',None,A,LANDED),
('d-no-continued',OP,'			return "continued", nil\n','			return "", iamdomain.ErrProofUnstated\n',None,T,PROOFS),
('d-without-a-factor',OP,'if p.Continues != nil && p.Factor != "" {','if p.Continues != nil {',None,T,PROOFS),
('d-without-counters',OP,'if p.Continues != nil && p.Factor != "" {','if p.Factor != "" {',None,T,PROOFS),
('d-confirm-here',RO,within('func (s *Service) stepUpWithFactor','elsewhere: found.Elsewhere, ',''),None,None,A,CONF),
('d-confirm-on-old-rows',RO,within('func (s *Service) stepUpWithFactor','after: provedOn(found), ',''),None,None,A,CONF),
('d-confirm-on-the-factor',RO,within('func (s *Service) stepUpWithFactor','continues(replaced, factor.credential)','iamdomain.SessionProof{Factor: factor.credential}'),None,None,A,CONF),
('d-first-here',TO,'how.elsewhere, how.after = true, stored.Position','how.after = stored.Position',None,A,FIRST),
('d-first-on-old-rows',TO,'how.elsewhere, how.after = true, stored.Position','how.elsewhere = true',None,A,FIRST),
('d-signed-out-opens',LO,'if errors.Is(closeErr, iamdomain.ErrSessionEnded) {','if errors.Is(closeErr, iamdomain.ErrSessionEnded) {\n			closeErr, closed.Outcome = nil, statelog.OutcomeApplied\n		}\n		if false {',None,A,GONE),
('d-first-signed-out-stays',TO,'	case aside.status == http.StatusUnauthorized:\n		aside.replay(w)\n','',None,A,GONE),
('n-refusal-replaces',RT,'if w.fallback != nil && !anothersToGive(w.fallback.err) && anothersToGive(h.err) {','if false {',None,T,'TestALaterRefusalNeverReplacesAnUnknown'),
('n-proof-asked-about',OP,'	return cmp.Or(authored(a.By), unstated)','	_ = unstated\n	return cmp.Or(authored(a.By), error(nil))',None,T,'TestAProofNoNodeWouldTakeIsAskedOfNone'),
('n-row-unsaid',OP,'			// SAID HERE, where the row is: the next node may answer, and nothing else\n			// says that this one can\'t.\n			log.WarnContext(ctx, "identity_sign_in_row_unreadable", "error", err)\n','',None,T,'TestANodeThatCannotReadARowLogsItWhereTheNextAnswers'),
('d-close-unarbitrated',DE,'w.request(ctx, &rec, opID, statelog.PatternArbitrated, decide))\n	return result, err\n}\n','w.request(ctx, &rec, opID, statelog.PatternArbitrated, func(tx *sql.Tx) error { _ = decide(tx); return nil }))\n	return result, err\n}\n',None,I,'TestAReplacedSessionSignedOutMeanwhileIsNotClosedAgain'),
('d-logged-alike',OP,'return "continued", nil','return "issuer", nil',None,T,'TestTheRecordingNodeLogsHowASessionWasProved'),
]
# (name, file, old, new, pkg, test): a None before the package is filler
BREAKS=[(b[0],b[1],b[2],b[3],b[-2],b[-1]) for b in BREAKS]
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
