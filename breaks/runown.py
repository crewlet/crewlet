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
BREAKS=[
('own-first-over-anything',O,'	if e.FirstFactor && slices','	if false && slices',I,OWN),
('own-revoked-factor-held',O,'c.Method.SecondFactor() && c.RevokedAt.IsZero()','c.Method.SecondFactor()',I,OWN),
('own-app-beside-the-old',O,'append(withoutMethod(held, MethodTOTP),','append(slices.Clone(held),',I,OWN),
('own-codes-with-no-app',O,'	if !slices.ContainsFunc(held, unrevoked(MethodTOTP)) {','	if false {',I,OWN),
('own-codes-beside-a-revoked-app',O,'slices.ContainsFunc(held, unrevoked(MethodTOTP))','slices.ContainsFunc(held, func(c Credential) bool { return c.Method == MethodTOTP })',I,OWN),
('own-codes-beside-the-old',O,'append(withoutMethod(held, MethodRecovery),','append(slices.Clone(held),',I,OWN),
('own-any-password',O,'return c.ID == o.Proved && proved(c)','return proved(c)',I,OWN),
('own-revoked-password',O,'return c.ID == o.Proved && proved(c)','return c.ID == o.Proved || proved(c) && c.ID == o.Proved',I,OWN),
('own-password-unchecked',O,'		Check: func(p Person, _ Counters) error { return in.Check(p.Credentials) },\n','',I,OWN),
('own-surface-first-unsaid',TO,'FirstFactor: restricted, ','',A,'TestAPasswordNeverEnrolsOverASecondFactor'),
('split-retry-shows-no-link',D,'LinkExpiresAt: row.ExpiresAt}, nil','LinkClosed: true}, nil',I,RETRY+'|TestAFirstPasswordLinkIsDerivedFromItsPerson'),
('split-retry-shows-a-dead-link',D,'found && row.stands(w.Fleet) && row.Verifier','found && row.Verifier',I,'Test.*Link.*|Test.*Retr.*|'+RETRY),
('split-link-expiry-unread',D,'		link.ExpiresAt = done.LinkExpiresAt\n','',I,RETRY),
('split-name-unsealed',D,'nameSealed: in.NameSealed, emailSealed: in.EmailSealed','nameSealed: in.Login, emailSealed: in.EmailSealed',I,'Test.*Seal.*|Test.*Name.*|Test.*PeopleLimit.*|TestThePeople.*|TestASealed.*'),
('split-create-unlimited',D,'		if limit, err = w.limitOfPeople(ctx); err != nil {\n			return createdSealed{}, err\n		}\n','',I,'Test.*Seal.*|Test.*Name.*|Test.*PeopleLimit.*|TestThePeople.*|TestASealed.*'),
('split-issue-secret-lost',D,'		issued.Secret = secret\n','		_ = secret\n',I,ISSUE),
('split-minted-verifier-unread',D,'(in.Minted && stored.Verifier != in.Verifier)','false',I,'TestAMintedLink.*'),
('split-minted-unsaid',D,'		Minted: in.Link != nil, Seat: seat,','		Seat: seat,',I,'TestAMintedLink.*'),
('split-unclaimed-unsaid',D,'		Unclaimed: in.Unclaimed, OpID: in.OpID','		OpID: in.OpID',I,'TestAMintedLink.*|TestAFirstPersonInvitation.*'),
('split-redeemed-name-unsealed',D,'nameSealed: sealedName, emailSealed: sealedEmail, blind: blind','nameSealed: sealedName[:0] + in.Login, emailSealed: sealedEmail, blind: blind',I,'Test.*Seal.*|Test.*Name.*|Test.*PeopleLimit.*|TestThePeople.*|TestASealed.*'),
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
