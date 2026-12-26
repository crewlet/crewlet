"""run_p4c.py: breaks on purpose the trial of a changed settings file; every break must turn its test red."""
import sys
SP='./internal/settingsfile/'; CP='./internal/config/'; PP='./internal/engineparent/'; EP='./internal/engine/'; AP='./internal/api/'; XP='./cmd/crewlet/'
CF='internal/settingsfile/change.go'; TF='internal/settingsfile/trial.go'; AF='internal/settingsfile/accesslist_linux.go'; RF='internal/settingsfile/replaceable.go'; SF='internal/settingsfile/settingsfile.go'
NF='internal/config/nodefile.go'
RP='internal/engineparent/run.go'; PF='internal/engineparent/engineparent.go'
AW='internal/engine/away.go'; NS='internal/engine/nodesettings.go'
AS='internal/api/nodesettings.go'
XF='cmd/crewlet/nodefile.go'; ES='cmd/crewlet/enginestart.go'; MA='cmd/crewlet/main.go'; CT='cmd/crewlet/caretaker.go'; FS='cmd/crewlet/fleetsettings.go'
STAYS='TestAChangeStaysOnceTheNodeIsAtWorkWithIt'; BACK='TestAChangeTheNodeDidNotGetToWorkWithIsTakenBack'; NONE='TestWhatStandsInForAnEngineTriesNothing'; EDIT='TestAnEditIsNeverWrittenOver'
KILL='TestAProcessMayBeKilledAnywhere'; NOT='TestAChangeThatIsNotMadeLeavesEverythingAsItWas'; CHANGED='TestAChangeThatWasNotTriedCanBeChangedAgain'; ALONE='TestAChangeIsItsOwnNodesAlone'
CANT='TestAChangeThatCannotBeSettledIsNotGoneBy'; DAMAGED='TestADamagedRecordIsAnError'; LIST='TestAChangedFileKeepsItsAccessList'
HEAR='TestAParentPassesOverWhatItDoesNotKnow'; UNSAYS='TestAnEngineTakesBackThatItIsStartedAgain'
WORK='TestANodeIsAtWorkOnceTheOthersCountOnIt'; KEEPS='TestWhatKeepsASettingsFileAsItIs'; BECAME='TestANodeSaysWhatBecameOfItsLastChange'; OTHER='TestANodesSettingsAreReadFromAnyOther'
ANSWER='TestANodesSettingsAreAnsweredAsItSaysThem'; WHY='TestWhyNothingInANodesFileIsChangedIsARefusalOfItsOwn'
KEPT='TestChangedSettingsStayOnceTheNodeIsAtWork'; FAILS='TestAnEngineThatFailsWithChangedSettingsIsFollowedByOneWithTheOld'; LATE='TestANodeThatIsNotAtWorkInTimeGoesBack'; HANGS='TestAStartThatHangsOnTrialIsEnded'
PROVEN='TestWhatStandsInForAnEngineGoesByProvenSettings'; WHOLE='TestANodeKeepsOnlyTheSettingsItGetsToWorkWith'; ONCE='TestAnEngineThatFailedIsCountedOnce'; AGAIN='TestAStoppedNodesFileIsReadAgain'; PRINT='TestANodesSettingsArePrinted'
BREAKS=[
# The change, and what lies beside the file of it.
('keeps-the-old-text',CF,'var passing = []string{nextSuffix, beforeSuffix, triedSuffix}\n','var passing = []string{nextSuffix, beforeSuffix}\n',SP,STAYS),
('opens-the-old-text',RF,'	return to.Chmod(is.Mode().Perm()) // Last, because both of the others change it.\n','	return to.Chmod(0o644)\n',SP,STAYS),
('forgets-what-became-of-it',CF,'	return errors.Join(f.drop(node, passing), f.note(node, c))\n','	return errors.Join(f.drop(node, passing), os.Remove(f.beside(node, recordSuffix)))\n',SP,STAYS),
('settles-it-as-it-is-made',CF,'&record{Change: Change{Asked: asked}, Before','&record{Change: Change{Asked: asked, State: ChangeKept, SettledAt: time.Now()}, Before',SP,STAYS),
('settles-it-as-it-is-begun',TF,'			c.State = ChangeTrying\n			return f, &c.Change, hostbox.SyncDir(filepath.Dir(f.target))\n','			_ = hostbox.SyncDir(filepath.Dir(f.target))\n			return f, &c.Change, f.settle(node, c, ChangeKept, "")\n',SP,STAYS),
('tries-it-again',TF,'''		if err = os.Rename(f.beside(node, beforeSuffix), f.beside(node, triedSuffix)); err == nil {
''','''		if _, err = os.Stat(f.beside(node, beforeSuffix)); err == nil {
''',SP,BACK),
('takes-it-back-and-forgets-it',CF,'	return f.settle(node, lies.change, ChangePutBack, why)\n','	return errors.Join(f.drop(node, passing), os.Remove(f.beside(node, recordSuffix)))\n',SP,BACK),
('loses-the-reason',TF,'	lies.change.Why = textcut.Within(why, whyMost)\n','	_ = textcut.Within(why, whyMost)\n',SP,BACK),
('keeps-all-of-a-long-reason',TF,'	lies.change.Why = textcut.Within(why, whyMost)\n','	_, lies.change.Why = textcut.Within, why\n',SP,BACK),
('writes-over-the-reason',CF,'	if c.Why == "" {\n','	if why != "" {\n',SP,BACK),
('has-the-stand-in-try-it',TF,'	case state == ChangeUntried && !tries:\n		return f, nil, nil\n','',SP,NONE),
('puts-it-back-over-an-edit',CF,'''	case l.now == l.change.Before:
		return ChangePutBack
	}
	return ChangeOverwritten
''','''	case l.now == l.change.Before:
		return ChangePutBack
	case l.old != "":
		return ChangeTrying
	}
	return ChangeOverwritten
''',SP,EDIT),
('counts-an-edit-as-the-change',TF,'''	if state == ChangeTrying {
		state = ChangeKept
	}
''','''	state = ChangeKept
''',SP,EDIT),
('believes-the-record',CF,'	case l.now == l.change.After && l.old == triedSuffix:\n		return ChangeTrying\n','	case l.change.State == "" && l.old != "":\n		return ChangeTrying\n',SP,KILL),
('leaves-the-old-text-of-nothing',TF,'			_ = f.drop(node, passing)\n','',SP,KILL),
('says-no-reason-for-one-never-made',TF,'			why = "the process that was to change the file ended before it did"\n','',SP,KILL),
('blames-a-process-that-put-it-back',TF,'		if state == ChangePutBack && lies.old != "" {\n','		if state == ChangePutBack {\n',SP,KILL),
('writes-over-an-edit',CF,'''	if now.target != f.target || !bytes.Equal(now.text, base) {
		return ErrEdited
	}
''','''	_ = now
''',SP,NOT),
('makes-one-over-one-being-tried',CF,'''		case ChangeTrying:
			return fmt.Errorf("settingsfile: change %s: %w", f.path, ErrTrying)
''','',SP,NOT),
('forgets-the-one-before',CF,'err = errors.Join(err, f.drop(node, anew), f.note(node, lies.change))','err = errors.Join(err, f.drop(node, anew), f.note(node, nil))',SP,NOT),
('leaves-a-half-made-one',CF,'err = errors.Join(err, f.drop(node, anew), f.note(node, lies.change))','err = errors.Join(err, f.note(node, lies.change))',SP,NOT),
('changes-what-is-no-file',CF,'''	if err := f.Replaceable(); err != nil {
		return err
	}
	if f.unheld''','''	if f.unheld''',SP,NOT),
# A change that is changed again.
('puts-back-what-the-first-change-made',CF,'''		case ChangeUntried:
			made.Before, made.Former, anew = lies.change.Before, lies.change, []string{nextSuffix}
''','',SP,CHANGED),
('has-the-second-wait-for-the-first',CF,'''			made.Before, made.Former, anew = lies.change.Before, lies.change, []string{nextSuffix}
''','''			return fmt.Errorf("settingsfile: change %s: %w", f.path, ErrTrying)
''',SP,CHANGED),
('knows-it-by-who-asked-first',CF,'''			made.Before, made.Former, anew = lies.change.Before, lies.change, []string{nextSuffix}
''','''			made.Before, made.Former, anew = lies.change.Before, lies.change, []string{nextSuffix}
			made.Asked = lies.change.Asked
''',SP,CHANGED),
('takes-the-first-text-for-an-edit',CF,'		lies.change = former\n','		_ = former\n',SP,CHANGED),
('drops-the-old-text-of-the-first',CF,'lies.change.Before, lies.change, []string{nextSuffix}\n','lies.change.Before, lies.change, passing\n',SP,CHANGED),
('shares-one-change-among-nodes',CF,'	return dir + lockPrefix(name) + node + suffix\n','	return dir + lockPrefix(name) + "a" + suffix\n',SP,ALONE),
('starts-with-one-it-cant-mark',TF,'''	before.release, f.release = f.release, nil
	if c.State == ChangePutBack {
''','''	if c.State != ChangePutBack {
		return f, nil, err
	}
	before.release, f.release = f.release, nil
	if c.State == ChangePutBack {
''',SP,CANT),
('lets-go-of-the-file-it-goes-by',TF,'	before.release, f.release = f.release, nil\n','	f.Release()\n',SP,CANT),
('takes-a-damaged-record-for-none',CF,'''	if err != nil {
		return found{}, fmt.Errorf("settingsfile: read what was changed in %s: %w", f.path, err)
	}
''','''	if err != nil {
		return found{}, nil
	}
''',SP,DAMAGED),
('leaves-the-access-list-behind',AF,'		return unix.Fsetxattr(int(to.Fd()), accessList, list[:size], 0)\n','		_ = list[:size]\n		return nil\n',SP,LIST),
('leaves-the-folders-access-list',AF,'	err = unix.Fremovexattr(int(to.Fd()), accessList)\n','	err = nil\n',SP,LIST),
('tells-of-the-others-without-its-lock',SF,'	if f.target == "" || f.unheld != nil {\n		return nil, f.unheld\n	}\n','	if f.target == "" {\n		return nil, nil\n	}\n',SP,'TestAProcessWithoutItsLockChangesNothing'),
('changes-the-file-without-its-lock',CF,'	if f.unheld != nil {\n		return f.unheld\n	}\n','',SP,'TestAProcessWithoutItsLockChangesNothing'),
('says-for-ever-that-it-has-no-lock',SF,'	f.release, f.unheld = release, nil\n','	f.release = release\n',SP,'TestAProcessWithoutItsLockChangesNothing'),
# Whose the file is.
('names-the-node-by-the-file-alone',NF,'	return ResolveNodeID(&Bootstrap{Node: Node{ID: id}}, r)\n','	_ = r\n	return id, nil\n',CP,'TestTheNodeOfAFileIsTheOneThatStartsWithIt'),
('names-the-node-by-its-variable-alone',NF,'	return ResolveNodeID(&Bootstrap{Node: Node{ID: id}}, r)\n','	_ = id\n	return ResolveNodeID(&Bootstrap{}, r)\n',CP,'TestTheNodeOfAFileIsTheOneThatStartsWithIt'),
# What the parent process hears.
('passes-over-what-is-unsaid',RP,'		case r.Unsaid:\n			said = report{}\n','		case r.Unsaid:\n',PP,HEAR+'|'+UNSAYS),
('hears-no-word-after-it',RP,'		case r.Unsaid:\n			said = report{}\n','		case r.Unsaid:\n			return report{}\n',PP,HEAR),
('says-something-else',PF,'p.say(report{Unsaid: true})','p.say(report{Again: true})',PP,UNSAYS),
# The node at work.
('is-at-work-as-its-start-is-over',AW,'	if e.orders.started.is() && e.HoldsPresence() {\n','	if e.orders.started.is() {\n',EP,WORK),
('is-at-work-as-it-has-its-presence',AW,'	if e.orders.started.is() && e.HoldsPresence() {\n','	if e.HoldsPresence() {\n',EP,WORK),
('asks-only-as-it-has-its-presence',AW,'	e.orders.started.say()\n	e.isAtWork()\n','	e.orders.started.say()\n',EP,WORK),
('asks-only-as-its-start-is-over',AW,'	e.away.joined()\n	e.isAtWork()\n','	e.away.joined()\n',EP,WORK),
# What the node says of the change.
('changes-a-file-that-is-being-tried',NS,'''	case last != nil && last.State == settingsfile.ChangeTrying:
		return &SettingsRefusal{Code: SettingsChanging}
''','',EP,KEEPS),
('takes-an-untried-change-for-an-edit',NS,'	case another && (last == nil || last.State != settingsfile.ChangeUntried):\n','	case another:\n',EP,KEEPS),
('says-the-change-before-who-shares',NS,'	if out.Refusal = s.refuses(node, now, unread); out.Refusal == nil {\n','	if out.Refusal = s.refuses(node, now, unread); out.Refusal == nil || change != nil {\n',EP,KEEPS),
('takes-an-unknown-change-for-none',NS,'''	case unknown != nil:
		return untold(unknown)
''','''	case unknown != nil:
		return nil
''',EP,KEEPS),
('says-a-settled-change-no-more',NS,'	out.Change = change\n','	if change != nil && !change.State.Settled() {\n		out.Change = change\n	}\n',EP,BECAME),
('says-nothing-of-the-change',NS,'	out.Change = change\n','',EP,BECAME+'|'+OTHER),
('answers-no-change',AS,'	writeJSON(w, http.StatusOK, nodeSettings{NodeSettings: says, Refusal: unchangedFor(says.Refusal)})\n','	says.Change = nil\n	writeJSON(w, http.StatusOK, nodeSettings{NodeSettings: says, Refusal: unchangedFor(says.Refusal)})\n',AP,ANSWER),
('has-no-code-for-a-change',AS,'	case engine.SettingsChanging:\n','	case "changing now":\n',AP,WHY),
# One start with changed settings.
('keeps-it-without-a-word',ES,'	if err := s.parent.Unsay(); err != nil {\n','	if err := error(nil); err != nil {\n',XP,KEPT),
('keeps-it-before-the-node-is-at-work',ES,'''	select {
	case <-ctx.Done():
		return
	case <-atWork:
	}
''','''	_, _ = ctx, atWork
''',XP,KEPT),
('takes-back-a-word-said-since',ES,'''	if s.told {
		return
	}
''','',XP,KEPT),
('leaves-the-parent-unasked',ES,'	if err := s.parent.Again(s.flags.startedAgain(s.imported)...); err != nil {\n		log.Error("parent_not_told", "error", err.Error(),\n			"detail", "the process beside the engine couldn\'t be told that the node tries','	if err := error(nil); err != nil {\n		log.Error("parent_not_told", "error", err.Error(),\n			"detail", "the process beside the engine couldn\'t be told that the node tries',XP,KEPT),
('goes-on-trying-one-at-work',XF,'	f.open = false\n	f.log.Info("settings_change_kept", f.about()...)\n','	f.log.Info("settings_change_kept", f.about()...)\n',XP,KEPT),
('tells-the-parent-that-it-failed',ES,' || tried && s.parent.Beside() {\n',' || tried && false {\n',XP,FAILS+'|'+LATE),
('drops-why-it-failed',XF,'''	if err := f.at.Failed(f.node, why); err != nil {
''','''	if err := error(nil); err != nil {
''',XP,FAILS+'|'+LATE),
('keeps-one-that-was-told-to-go-down',XF,'''	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open {
		return false
	}
	f.open = false
	why :=''','''	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open {
		return false
	}
	if told {
		return f.at.Kept(f.node) == nil
	}
	f.open = false
	why :=''',XP,FAILS),
('blames-the-node-for-its-stop',XF,'	case err != nil && !told:\n','	case err != nil:\n',XP,FAILS),
('imports-the-company-again',ES,'s.parent.Again(s.flags.startedAgain(s.imported)...)','s.parent.Again(s.flags.startedAgain(false)...)',XP,FAILS),
('never-imports-the-company',ES,'s.parent.Again(s.flags.startedAgain(s.imported)...)','s.parent.Again(s.flags.startedAgain(true)...)',XP,FAILS),
('looks-at-no-clock',XF,'time.AfterFunc(engine.NodeReturnWait(), f.timeIsUp)','time.AfterFunc(24*time.Hour, f.timeIsUp)',XP,LATE),
('ends-a-node-at-work',XF,'''	if !f.open {
		return
	}
	f.late = true
''','''	f.late = true
''',XP,LATE),
('ends-no-run-that-comes-late',XF,'	if f.stop = stop; f.late {\n','	if f.stop = stop; f.late && false {\n',XP,LATE),
('says-lateness-alone',XF,'	case f.late && err != nil && !errors.Is(err, errLate):\n','	case false:\n',XP,LATE),
('waits-for-what-hangs',XF,'	f.forced.Start(context.Background())\n','',XP,HANGS),
('has-the-stand-in-go-by-the-change',XF,'		f.goes, unread = f.at.Proven(f.node)\n','		_, unread = f.at.Proven(f.node)\n',XP,PROVEN),
('has-the-stand-in-begin-it',XF,'	f := takeNodeFile(ctx, cfg, (*settingsfile.File).Settle, log)\n','	f := takeNodeFile(ctx, cfg, (*settingsfile.File).Begin, log)\n',XP,PROVEN),
('leaves-a-failed-one-for-the-engine',XF,'''	f.at, f.change, f.unsettled = settle(f.at, f.node)
''','''	if f.unsettled = nil; log == nil {
		f.at, f.change, f.unsettled = settle(f.at, f.node)
	}
''',XP,PROVEN),
('finds-its-own-settings-changed',XF,'	if now, err = now.Proven(f.node); err != nil || now.Same(f.goes) {\n','	if now.Same(f.goes) {\n',XP,PROVEN+'|'+AGAIN),
('starts-the-engine-by-the-file-as-it-lies',MA,'flags.cfg.loadForRun(context.Background(), start.file.tierA, flags.set,','flags.cfg.loadForRun(context.Background(), flags.cfg.loadTierA, flags.set,',XP,'TestAnEngineGoesByTheOldTextWhereNothingCanBeSettled'),
('goes-by-an-untried-change-without-its-lock',XF,'		f.at, f.unsettled = f.at.Proven(f.node)\n','		f.unsettled = nil\n',XP,'TestAnEngineGoesByTheOldTextWhereNothingCanBeSettled'),
('never-says-that-the-node-is-at-work',MA,'	go start.follow(ctx, e.AtWork(), log)\n','	_ = start.follow\n',XP,WHOLE),
('never-has-the-next-engine-started',MA,'	start.file = engineFile(context.Background(), flags.cfg, log)\n	start.comesBack(log)\n','	start.file = engineFile(context.Background(), flags.cfg, log)\n',XP,WHOLE),
('tells-the-fleet-by-the-changed-settings',XF,'	file, _ := f.at.Proven(f.node) // As it lies there, where that can\'t be told.\n	return f.cfg.parseTierA(file)\n','	return f.cfg.parseTierA(f.at)\n',XP,ONCE),
# What a person reads of it.
('prints-no-change',FS,'	if c := v.Change; c != nil {\n','	if c := v.Change; c != nil && false {\n',XP,PRINT),
('prints-one-that-was-kept-as-tried',FS,'		return "The node got to work with that."\n','		return "The node\'s next start tries that."\n',XP,PRINT),
('prints-no-reason',FS,' It says why: " + c.Why\n','"\n',XP,PRINT),
]
def broken(s,old,new):
    if callable(old): return old(s)
    if s.count(old)!=1: return None
    return s.replace(old,new)
if __name__=='__main__':
    if sys.argv[1:2]==['--check']:
        import collections, glob, os, re
        bad=0
        for name,file,old,new,*_ in BREAKS:
            s=open(file).read()
            if broken(s,old,new) in (None,s): print('NOT ONCE',name,s.count(old)); bad+=1
        print(len(BREAKS),'breaks,',bad,'not found'); print([n for n,c in collections.Counter(b[0] for b in BREAKS).items() if c>1])
        for b in BREAKS:
            for t in b[5].split('|'):
                if not any(f'func {t}(' in open(f).read() for f in glob.glob(b[4]+'*_test.go')): print('NO TEST',t,'for',b[0])
