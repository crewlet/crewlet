"""run_p4b.py: breaks on purpose what says a node's settings; every break must turn its test red."""
import sys
SP='./internal/settingsfile/'; LP='./internal/flock/'; CP='./internal/config/'; EP='./internal/engine/'; AP='./internal/api/'; XP='./cmd/crewlet/'
SF='internal/settingsfile/settingsfile.go'; RF='internal/settingsfile/replaceable.go'; MF='internal/settingsfile/mount_linux.go'
LF='internal/flock/flock.go'
IF='internal/config/inforce.go'; BF='internal/config/bootstrap.go'; NF='internal/config/nodefile.go'; SR='internal/config/settingrules.go'
NS='internal/engine/nodesettings.go'; FN='internal/engine/fleetnodes.go'; DN='internal/engine/downnode.go'
AS='internal/api/nodesettings.go'; SI='internal/api/standin.go'; CA='internal/assistant/catalog/api.go'
FS='cmd/crewlet/fleetsettings.go'; NG='cmd/crewlet/nodeflags.go'; CT='cmd/crewlet/caretaker.go'; MA='cmd/crewlet/main.go'
SAME='TestAFileIsTheSameWhileTheNextStartReadsTheSame'; EACH='TestNodesThatGoByOneFileFindEachOther'; LOOK='TestALockThatCannotBeLookedAtIsAnError'; NOF='TestWhatIsNoFileIsLeftAlone'
BUT='TestAFileIsReplacedOnlyWhereNothingButItsTextChanges'; TAKES='TestAFileIsReplaceableWhereItsFolderTakesAnother'; GONE='TestAFileThatIsGoneIsNeitherReplaceableNorFixed'; MOUNT='TestAMountIsToldFromWhatIsInOne'
HELD='TestLookingWhetherALockIsHeldTakesItFromNobody'
GIVES='TestWhatANodeRunsWithSaysWhatGivesIt'; IDS='TestTheIDInForceSaysWhereItIsFrom'; NONE='TestAFileNobodyStartsWithHasNothingInForce'; NAME='TestWhatManagesANodesFileIsAName'; RULE='TestEverySettingHasARule'
SAYS='TestANodeSaysWhatItsFileGivesAndWhatItRunsWith'; KEEPS='TestWhatKeepsASettingsFileAsItIs'; OTHER='TestANodesSettingsAreReadFromAnyOther'; MADE='TestNoSettingsAreMadeUp'
ANSWER='TestANodesSettingsAreAnsweredAsItSaysThem'; WHY='TestWhyNothingInANodesFileIsChangedIsARefusalOfItsOwn'; CANT='TestSettingsThatCantBeReadAreRefused'; ASK='TestAskCrewletReadsWhatSomebodyGaveANode'
OWN='TestAnAdminReadsADownNodesSettingsAtItsOwnAddress'; NOBODY='TestNobodyElseHasAFailedNodeStarted'; POSTURE='TestThePostureMatrix'
RUNS='TestANodeSaysWhatItRunsWith'; PRINT='TestANodesSettingsArePrinted'; FLAGS='TestEveryFlagThatGivesASettingIsSaidTo'; AGAIN='TestAStoppedNodesFileIsReadAgain'
BREAKS=[
# The file where it lies.
('takes-another-text-for-the-same',SF,' && bytes.Equal(f.text, other.text)',' && (bytes.Equal(f.text, other.text) || true)',SP,SAME),
('takes-another-place-for-the-same',SF,'f.target == other.target && ','',SP,SAME),
('takes-no-file-for-the-same',SF,'	return f != nil && other != nil && f.target','	return f == nil || other == nil || f.target',SP,SAME),
('holds-by-the-links-name',SF,'''	dir, name := filepath.Split(f.target)
	release, err :=''','''	dir, name := filepath.Split(f.path)
	release, err :=''',SP,EACH),
('takes-another-files-lock',SF,' || strings.Contains(other, separator) {\n',' {\n',SP,EACH),
('counts-every-lock-as-held',SF,'		if held {\n','		if held || true {\n',SP,EACH),
('finds-itself',SF,'!isLock || !ends || other == node || ','!isLock || !ends || ',SP,EACH),
('never-lets-go',SF,'	f.release()\n	f.release = nil\n','	f.release = nil\n',SP,EACH),
('passes-a-lock-over',SF,'''			return nil, fmt.Errorf("settingsfile: whether %s goes by %s too: %w", other, f.path, err)
''','''			continue
''',SP,LOOK),
('holds-a-lock-beside-no-file',SF,'''	if f.target == "" {
		return nil
	}
''','',SP,NOF),
('looks-for-one-beside-no-file',SF,'''	if f.target == "" {
		return nil, nil
	}
''','',SP,NOF),
('fails-where-no-lock-can-be-put',SF,'	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EROFS):\n','	case errors.Is(err, fs.ErrPermission) && false, errors.Is(err, syscall.EROFS) && false:\n',SP,TAKES),
('replaces-a-pipe',RF,'	case !l.file:\n','	case !l.file && false:\n',SP,BUT+'|'+NOF),
('replaces-a-mount',RF,'	case l.mounted:\n','	case l.mounted && false:\n',SP,BUT),
('replaces-on-a-read-only-disk',RF,'	case errors.Is(l.closed, unix.EROFS):\n','	case errors.Is(l.closed, unix.EROFS) && false:\n',SP,BUT),
('replaces-in-a-closed-folder',RF,'	case l.closed != nil:\n','	case l.closed != nil && false:\n',SP,BUT),
('says-nothing-of-who-may-write',RF,'	case errors.Is(l.closed, unix.EACCES):\n','	case errors.Is(l.closed, unix.EACCES) && false:\n',SP,BUT),
('keeps-root-out',RF,'	case l.user == root:\n','	case l.user == root && false:\n',SP,BUT),
('takes-anybodys-file',RF,'	case l.owner != l.user:\n','	case l.owner != l.user && false:\n',SP,BUT),
('takes-another-groups-file',RF,'	case !slices.Contains(l.groups, l.group):\n','	case !slices.Contains(l.groups, l.group) && false:\n',SP,BUT),
('asks-only-whether-it-can-read',RF,'unix.W_OK|unix.X_OK','unix.R_OK|unix.X_OK',SP,TAKES),
('calls-a-lost-file-fixed',RF,'		return fmt.Errorf("settingsfile: look at %s: %w", f.path, err)\n','		return &Fixed{Path: f.path, Why: err.Error()}\n',SP,GONE),
('sees-no-mount',MF,'err == nil && is.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0','err == nil && is.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0 && false',SP,MOUNT),
('sees-a-mount-everywhere',MF,'err == nil && is.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0','err == nil',SP,MOUNT),
('wants-a-lock-file',LF,'''	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("flock: opening %s: %w", path, err)
''','''	if err != nil {
		return false, fmt.Errorf("flock: opening %s: %w", path, err)
''',LP,HELD),
('says-that-nobody-holds-it',LF,'	defer func() { _ = probe.Close() }()\n	return Pinned(probe)\n','	defer func() { _ = probe.Close() }()\n	_, err = Pinned(probe)\n	return false, err\n',LP,HELD),
# What a node runs with, and what gives it.
('names-the-file-for-a-flag',IF,'			row.From, row.By = FromFlag, flag\n','			row.By = flag\n',CP,GIVES),
('names-no-flag',IF,'			row.From, row.By = FromFlag, flag\n','			row.From = FromFlag\n',CP,GIVES),
('leaves-the-defaults-out',IF,'''		rows[p.setting] = SettingInForce{Path: p.setting, Value: p.shown(held),
''','''		if _, given := rows[p.setting]; !given {
			return
		}
		rows[p.setting] = SettingInForce{Path: p.setting, Value: p.shown(held),
''',CP,GIVES),
('leaves-out-what-the-file-empties',IF,'''		rows[p.setting] = SettingInForce{Path: p.setting, Value: p.nothing(), From: FromFile}
''','''		_ = p.nothing()
''',CP,GIVES),
('shows-a-credential-in-force',IF,'Value: p.shown(held),\n','Value: held,\n',CP,GIVES),
('reads-no-flag',IF,'''	if err = over(b); err != nil {
		return nil, err
	}
''','',CP,GIVES+'|'+NONE),
('says-nothing-for-an-empty-number',IF,'		return int64(0)\n','		return nil\n',CP,GIVES),
('calls-the-variables-id-a-default',IF,'		row.From, row.By = FromEnvironment, NodeIDEnvVar\n','		row.From = FromDefault\n',CP,IDS),
('calls-the-default-the-files',IF,'	default:\n		row.From = FromDefault\n','',CP,IDS),
('leaves-the-id-out',IF,'''	if rows["node.id"], err = idInForce(b, r); err != nil {
		return nil, err
	}
''','',CP,IDS),
('takes-any-text-for-a-tool',BF,' || strings.ContainsFunc(n.ManagedBy, unprintable) {\n',' {\n',CP,NAME),
('takes-a-tool-of-any-length',BF,'utf8.RuneCountInString(n.ManagedBy) > maxManagedBy || ','utf8.RuneCountInString(n.ManagedBy) > 1<<20 || ',CP,NAME),
('counts-a-tools-bytes',BF,'utf8.RuneCountInString(n.ManagedBy) > maxManagedBy','max(len(n.ManagedBy), utf8.RuneCountInString(n.ManagedBy)) > maxManagedBy',CP,NAME),
('decides-nothing-of-the-tool',SR,'''	"node.managed_by",
''','',CP,RULE),
# What the node says of itself.
('says-what-it-was-started-with',NS,'	file, unread := s.File.Now()\n','	file, unread := s.File, error(nil)\n',EP,SAYS+'|'+KEEPS),
('says-the-files-now-for-what-runs',NS,'''	goes := s.File
	if !runs {
		goes = file
	}
''','	goes := file\n',EP,SAYS),
('says-the-files-then-for-what-is-down',NS,'''	if !runs {
		goes = file
	}
''','',EP,SAYS),
('holds-an-edit-against-a-node-that-is-down',NS,'s.refuses(node, now, runs && !file.Same(s.File), unread)','s.refuses(node, now, !file.Same(s.File), unread)',EP,SAYS),
('fails-for-a-file-nobody-starts-with',NS,'		if err != nil && runs {\n','		if err != nil {\n',EP,SAYS),
('leaves-its-flags-out',NS,'config.InForce(goes.Text(), nil, s.Flags, s.Over)','config.InForce(goes.Text(), nil, nil, s.Over)',EP,SAYS),
('forgets-the-tool',NS,'	if tool := now.ManagedBy(nil); tool != "" {\n','	if tool := now.ManagedBy(nil); tool != "" && false {\n',EP,KEEPS),
('forgets-who-shares-it',NS,'	case len(others) > 0:\n','	case len(others) > 0 && false:\n',EP,KEEPS),
('says-the-edit-first',NS,'''	err := s.File.Replaceable()
''','''	if edited {
		return &SettingsRefusal{Code: SettingsEdited}
	}
	err := s.File.Replaceable()
''',EP,KEEPS),
('takes-what-it-cant-tell-for-a-yes',NS,'''	case err != nil:
		return untold(err)
	case len(others) > 0:
''','''	case len(others) > 0:
''',EP,KEEPS),
('takes-a-file-it-cant-read-for-a-yes',NS,'''	if unread != nil {
		return &SettingsRefusal{Code: SettingsUnreadable, Detail: textcut.Within(unread.Error(), nodeDetailMax)}
	}
''','''	if unread != nil {
		return nil
	}
''',EP,KEEPS),
('says-one-node-reads-as-many-do',NS,'oneOr(r.Nodes, " reads", " read")','oneOr(r.Nodes, " read", " read")',EP,KEEPS),
('answers-with-its-own-file',NS,'''	reply, err := f.ask(ctx, node, process, nodeRequest{Op: nodeSaysSettings})
''','''	if says, err := f.e.ownSettings(); err == nil {
		return says, nil
	}
	reply, err := f.ask(ctx, node, process, nodeRequest{Op: nodeSaysSettings})
''',EP,OTHER),
('takes-the-question-for-an-order',FN,'	if req.Op == nodeSaysSettings {\n','	if req.Op == nodeSaysSettings && false {\n',EP,OTHER),
('answers-for-nobody',NS,'''	if s == nil {
		return NodeSettings{}, errNoSettingsFile
	}
''','''	if s == nil {
		return NodeSettings{Node: node}, nil
	}
''',EP,MADE),
# What the API answers.
('answers-for-the-node-that-was-asked',AS,'''a.fleetNodes.Settings(r.Context(), r.PathValue("node"))''','''a.fleetNodes.Settings(r.Context(), "node-a")''',AP,ANSWER),
('leaves-out-that-nothing-refuses',AS,'''	Refusal map[string]any `json:"refusal"`
''','''	Refusal map[string]any `json:"refusal,omitempty"`
''',AP,ANSWER),
('leaves-nothing-out',AS,'''r.URL.Query().Get("defaults") == "false"''','''r.URL.Query().Get("defaults") == "none"''',AP,ANSWER),
('leaves-out-what-a-flag-gave',AS,'return s.From == config.FromDefault })','return s.From != config.FromFile })',AP,ANSWER),
('says-two-reasons-alike',AS,'''		code, hint = httpjson.CodeNodeSettingsUnwritable, byHand
''','',AP,WHY),
('leaves-the-tools-name-out',AS,'"make the change where "+why.Tool+" takes the file from"','"make the change where that tool takes the file from"',AP,WHY),
('takes-an-unknown-reason-for-none',AS,'''	return httpjson.Envelope(code, httpjson.Detail{"detail": why.Why(), "hint": hint})
''','''	if code == httpjson.CodeNodeSettingsUndecided && why.Code != engine.SettingsUndecided {
		return nil
	}
	return httpjson.Envelope(code, httpjson.Detail{"detail": why.Why(), "hint": hint})
''',AP,WHY),
('keeps-an-orders-advice',AS,'''		refusal.Fields["hint"] = "ask again in a moment, or ask the node itself at its own address"
''','',AP,CANT),
('answers-with-what-it-couldnt-read',AS,'''		refusal.Write(w)
		return
	}
''','''		_ = refusal
	}
''',AP,CANT),
('has-it-read-the-defaults',CA,'''	"GET /fleet/settings/{node}": {"defaults": {"false"}},
''','',AP,ASK),
('reads-them-to-anybody',SI,'''	if _, admin := b.ownAdmin(r); !admin {
''','''	if _, admin := b.ownAdmin(r); !admin && false {
''',AP,NOBODY),
('reads-them-for-another-node',SI,'''b.stopping.Load() || r.PathValue("node") != b.node {
''','''b.stopping.Load() {
''',AP,NOBODY),
('reads-them-while-it-goes',SI,'''	if b.down() == nil || b.stopping.Load() || ''','''	if b.down() == nil || ''',AP,NOBODY),
('reads-none-where-it-is-down',SI,'''	mux.HandleFunc("GET "+nodeSettingsPath, b.serveNodeSettings)
''','',AP,OWN),
# The command, and the process that answers.
('starts-the-engine-without-its-file',MA,'			opts.SettingsFile = flags.settingsFile(read.file)\n','',XP,RUNS),
('holds-nothing-while-it-runs',MA,'	defer goBy(context.Background(), read.file, nodeID, log)()\n','',XP,RUNS),
('holds-nothing-while-it-is-down',CT,'	c.ends = append(c.ends, goBy(ctx, c.file, nodeID, log))\n','',XP,RUNS),
('stands-in-without-its-file',CT,'	settings := flags.settingsFile(c.file)\n','	var settings *engine.SettingsFile\n',XP,RUNS),
('gives-nothing-by-a-flag',NG,'			out[setting] = "-" + given.Name\n','			_ = setting\n',XP,RUNS+'|'+FLAGS),
('leaves-the-refusal-out',FS,'	if v.Refusal != nil {\n','	if v.Refusal != nil && false {\n',XP,PRINT),
('prints-an-empty-table',FS,'	if len(v.Effective) == 0 {\n','	if len(v.Effective) < 0 {\n',XP,PRINT),
('asks-for-the-defaults',FS,'''		path += "?defaults=false"
''','''		path += ""
''',XP,PRINT),
('reaches-a-node-for-no-name',FS,'''	if node == "" {
		fmt.Fprintln(stderr, fleetSettingsUsage)
		return errUnnamedNode
	}
''','',XP,PRINT),
('forgets-a-flag',NG,'"api-port": "api.port",\n','\n',XP,FLAGS),
('names-another-setting',NG,'"api-host": "api.host"','"api-host": "api.port"',XP,FLAGS),
('says-what-was-overruled',NG,', given.Name == "log-level" && *f.debug:\n',':\n',XP,FLAGS),
('says-that-a-debug-of-false-gives',NG,'		case !over, given.Name == "debug" && !*f.debug, ','		case !over, ',XP,FLAGS),
('says-one-setting-for-no-log-file',NG,'''			out["logging.file"] = "-" + given.Name // No file, whatever the node's says of one.
''','''			out[setting] = "-" + given.Name
''',XP,FLAGS),
('goes-by-what-was-only-written-again',CT,'			if err != nil || now.Same(file) {\n','			if err != nil {\n',XP,AGAIN),
('goes-by-a-file-nobody-starts-from',CT,'config.ParseBootstrap(now.Text(), config.EnvOnly()); err == nil {\n','config.ParseBootstrap(now.Text(), config.EnvOnly()); err == nil || true {\n',XP,AGAIN),
]
def broken(s,old,new):
    if callable(old): return old(s)
    if s.count(old)!=1: return None
    return s.replace(old,new)
if __name__=='__main__':
    if sys.argv[1:2]==['--check']:
        bad=0
        for name,file,old,new,*_ in BREAKS:
            s=open(file).read()
            if broken(s,old,new) in (None,s): print('NOT ONCE',name,s.count(old)); bad+=1
        print(len(BREAKS),'breaks,',bad,'not found')
        import collections; print([n for n,c in collections.Counter(b[0] for b in BREAKS).items() if c>1])
