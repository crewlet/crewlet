"""run_p4d.py: breaks on purpose the change of a node's settings; every break must turn its test red."""
import sys
SP='./internal/settingsfile/'; CP='./internal/config/'; EP='./internal/engine/'; AP='./internal/api/'; ZP='./internal/authz/'; TP='./internal/events/types/'; KP='./internal/assistant/catalog/'; XP='./cmd/crewlet/'
CF='internal/settingsfile/change.go'
IF='internal/config/inforce.go'; NC='internal/config/nodechange.go'; CW='internal/config/changewarnings.go'; SR='internal/config/settingrules.go'
SC='internal/engine/settingschange.go'; NO='internal/engine/nodeorder.go'; SA='internal/engine/startsagain.go'; ST='internal/engine/nodestop.go'; AW='internal/engine/away.go'; NS='internal/engine/nodesettings.go'; FN='internal/engine/fleetnodes.go'; DN='internal/engine/downnode.go'
AC='internal/api/settingschange.go'; AS='internal/api/nodesettings.go'; AN='internal/api/fleetnodes.go'; AA='internal/api/app.go'; RQ='internal/api/httpjson/request.go'
AZ='internal/authz/rules.go'; EV='internal/events/types/nodeordered.go'; KA='internal/assistant/catalog/actions.go'
XF='cmd/crewlet/fleetset.go'; MA='cmd/crewlet/main.go'; NF='cmd/crewlet/nodeflags.go'
ORDER='TestWhatIsWrongWithAChangeIsSaidInOneOrder'; RESTARTS='TestAChangeOfItsSettingsRestartsTheNode'; CHECK='TestAChangeThatIsOnlyCheckedLeavesNoTrace'
FORCE='TestNothingForcesAFileThatTheNodeWouldNotStartWith'; ALONG='TestANodeThatRestartsTakesAChangeAlong'; AFTER='TestAChangeThatCannotBeMadeAfterAllIsNoOrder'
OTHER='TestSettingsAreChangedThroughAnyOther'; CROSS='TestAChangeCrossesAsItWasAsked'; BRINGS='TestWhatAChangeBringsIsToldFromWhatWasSo'; TAG='TestTheTagIsOfAllThatTheNodeSays'
LOOK='TestATextIsLookedAtBesideTheFile'; NOLOCK='TestAProcessWithoutItsLockChangesNothing'; ALIKE='TestTheGuideNamesWhatTheFleetHasAlike'
REACH='TestAChangeReachesTheNodeAsItWasAskedFor'; SAYS='TestARequestThatDoesNotSayWhatItChangesIsRefused'; REFUSAL='TestEveryRefusalOfAChangeIsAnsweredAsItIs'; TAGGED='TestTheSettingsAnswerIsHeldByItsTag'
ASK='TestAskCrewletsChangeOfANodesSettingsIsCheckedAndSaysThatItRestarts'; WHO='TestWhoGetsInToANodeIsAPersonsToChange'; HOLDS='TestWhatHoldsItsOwnAIInIsAPersonsToChange'
TYPED='TestASettingIsSentAsItWasTyped'; NONE='TestAChangeThatIsNoneReachesNoNode'; HAND='TestAChangeToMakeByHandIsHandedOver'; WAITS='TestWaitingForAChangeEndsAsItIsKeptOrNot'; NODE='TestANodeIsChangedAtTheTerminal'
BREAKS=[
# A text looked at beside the file.
('opens-the-copy',CF,'		err = f.stage(path, text)\n	}\n	if err != nil {\n		return fmt.Errorf("settingsfile: put','		err = os.WriteFile(path, text, 0o644)\n	}\n	if err != nil {\n		return fmt.Errorf("settingsfile: put',SP,LOOK),
('leaves-the-copy',CF,'	defer func() { _ = f.drop(node, only) }()\n	return look(path)\n','	return look(path)\n',SP,LOOK),
('keeps-what-it-found',CF,'	return look(path)\n','	_ = look(path)\n	return nil\n',SP,LOOK),
('trips-over-a-kill',CF,'	err := f.drop(node, only)\n	if err == nil {\n		err = f.stage(path, text)\n	}\n','	err := f.stage(path, text)\n',SP,LOOK),
('two-looks-at-once',CF,'	f.looking.Lock()\n	defer f.looking.Unlock()\n','',SP,LOOK),
('leaves-a-killed-look',CF,'triedSuffix, checkSuffix}\n','triedSuffix}\n',SP,LOOK),
('looks-without-its-lock',CF,'''	if f.unheld != nil {
		return f.unheld
	}
	f.looking.Lock()
''','''	f.looking.Lock()
''',SP,NOLOCK),
# What the settings' rules say.
('a-setting-that-is-none',SR,'		"platform_mail",    // Queued','		"platform_mails",    // Queued',CP,ALIKE),
('leaves-one-out',SR,'		"api.auth.tokens", "api.auth.oidc", // Who','		"api.auth.tokens", // Who',CP,ALIKE),
('one-with-a-procedure',SR,'		"artifacts.limits", // The','		"artifacts.limits", "store.path", // The',CP,ALIKE),
('passes-over-a-flag',IF,'		if flag := f.Flag(move.Path); flag != "" {\n','		if flag := f.Flag(move.Path); flag == "none" {\n',EP,ORDER),
('forgets-what-it-moves',NC,'		paths = append(paths, move.Path)\n	}\n	return paths, nil\n','		_ = move\n	}\n	return paths, nil\n',EP,ALONG),
('every-warning-is-new',CW,'Introduced: !before[keyOf(w)]','Introduced: before != nil',EP,BRINGS),
('no-warning-is-new',CW,'Introduced: !before[keyOf(w)]','Introduced: before == nil',EP,BRINGS),
('records-what-nothing-is-called',NC,'''		if p.is != nil {
			named''','''		if p.is != nil || p.setting != "" {
			named''',AP,REACH),
# The order in which a node judges.
('judges-before-it-is-at-work',SC,'''	t, err := e.takes(NodeOrder{Op: NodeRestart, Mode: e.askedMode, Now: c.Now, Force: c.Force, By: c.By})
	switch {
''','''	if _, early := e.settingsFile.judge(e.id, true, c); early != nil {
		return none, early
	}
	t, err := e.takes(NodeOrder{Op: NodeRestart, Mode: e.askedMode, Now: c.Now, Force: c.Force, By: c.By})
	switch {
''',EP,ORDER),
('takes-what-is-no-object',SC,'	if err := numbers.Decode(&patch); err != nil || patch == nil {\n','	if err := numbers.Decode(&patch); err != nil && patch != nil {\n',EP,ORDER),
('passes-over-the-tag',SC,'	case c.Base != "" && c.Base != lies.says.Tag:\n		return none, ErrSettingsMoved\n','',EP,ORDER),
('passes-over-the-flags',SC,'	if err == nil {\n		err = s.Flags.Overrides(changed.Moves)\n	}\n','',EP,ORDER),
('anybody-may',SC,'	case len(persons) > 0 && !c.Trusted:\n','	case len(persons) > 9 && !c.Trusted:\n',EP,ORDER),
('nobody-may',SC,'	case len(persons) > 0 && !c.Trusted:\n','	case len(persons) > 0:\n',EP,ORDER),
('goes-without-its-command-line',SC,'	if err = s.Over(changed.Is); err != nil {\n		return none, refusedSettings(err)\n	}\n	switch {\n	case lies.says.Refusal != nil:\n','	_ = s.Over(changed.Is)\n	switch {\n	case lies.says.Refusal != nil:\n',EP,ORDER),
('writes-what-another-tool-does',SC,'	case lies.says.Refusal != nil:\n		return none, lies.says.Refusal\n','',EP,ORDER),
('who-may-after-what-keeps-it',SC,'''	case len(persons) > 0 && !c.Trusted:
''','''	case lies.says.Refusal != nil:
		return none, lies.says.Refusal
	case len(persons) > 0 && !c.Trusted:
''',EP,ORDER),
('writes-what-only-a-person-can',SC,'''	case changed.Text == nil:
		return none, &SettingsRefusal{Code: SettingsByHand, Detail: changed.ByHand}
''','''	case changed.Text == nil:
		changed.Text = lies.text
''',EP,ORDER),
('spares-everything',SC,'	if err = e.sparesSettings(ctx, judged); err != nil && (!c.Force || isRefused(err)) {\n		return none, err\n	}\n','',EP,ORDER),
('asks-nobody',SC,'		err = e.mayGo(ctx, t.entry.Reason, starts)\n','		err = undecided(starts(ctx))\n',EP,ORDER),
('starts-with-anything',SC,'	starts := func(ctx context.Context) error { return e.startsWith(ctx, judged.text) }\n','	starts := func(context.Context) error { return nil }\n',EP,ORDER),
('claims-before-it-judges',SC,'	if err = e.sparesSettings(ctx, judged); err != nil','	e.away.put(t.entry)\n	if err = e.sparesSettings(ctx, judged); err != nil',EP,ORDER),
('writes-before-it-asks',SC,'	if err = e.sparesSettings(ctx, judged); err != nil','	_ = e.settingsFile.make(e.id, judged, c.By, e.now())\n	if err = e.sparesSettings(ctx, judged); err != nil',EP,ORDER),
# The restart that it is.
('forgets-the-mode',SC,'NodeOrder{Op: NodeRestart, Mode: e.askedMode, Now','NodeOrder{Op: NodeRestart, Now',EP,RESTARTS),
('checks-the-file-as-it-is',SA,'	return e.settingsFile.File.Staged(e.id, text, func','	return e.settingsFile.File.Staged(e.id, e.settingsFile.File.Text(), func',EP,RESTARTS),
('says-nothing-of-who',SC,'settingsfile.Asked{By: by.Name, ByKind: by.Kind,\n','settingsfile.Asked{ByKind: by.Kind,\n',EP,RESTARTS),
('restarts-for-nothing',SC,'	if err != nil || len(judged.moves) == 0 {\n		return none, err\n	}\n	if err = e.spares','	if err == nil && len(judged.moves) == 0 {\n		entry, _ := e.carryOut(ctx, t, from, func() error { return nil })\n		none.entry = &entry\n	}\n	if err != nil || len(judged.moves) == 0 {\n		return none, err\n	}\n	if err = e.spares',EP,RESTARTS),
('changes-the-file-and-stays',NO,'	if order.Op.goesDown() {\n		e.goDown(entry)\n','	if order.Op.goesDown() && len(t.settings) == 0 {\n		e.goDown(entry)\n',EP,RESTARTS),
('does-what-was-to-be-checked',SC,'	if c.Check {\n		return out, nil\n	}\n','',EP,CHECK),
('says-no-warning-of-a-check',SC,'	if c.Check {\n		return out, nil\n	}\n','	if c.Check {\n		return settingsOutcome{Moves: out.Moves, Warnings: none.Warnings}, nil\n	}\n',EP,CHECK),
# Force.
('forces-a-broker-that-cannot-start',SC,'err != nil && (!c.Force || isRefused(err)) {','err != nil && !c.Force {',EP,FORCE),
('forces-nothing-of-the-roles',SC,'err != nil && (!c.Force || isRefused(err)) {','err != nil {',EP,FORCE),
('forces-a-file-it-cannot-start-with',SC,'	if _, fails := errors.AsType[*WouldNotStart](err); err != nil && (!c.Force || fails) {\n','	if err != nil && !c.Force {\n',EP,FORCE),
('forces-past-no-doubt',SC,'	if _, fails := errors.AsType[*WouldNotStart](err); err != nil && (!c.Force || fails) {\n','	if err != nil {\n',EP,FORCE),
('forces-past-no-other',SC,'	if t.again || c.Force {\n','	if t.again {\n',EP,FORCE),
('counts-an-accounts-reservations',SC,'	case budget.Source != jetstream.BudgetServerStore || budget.Committed <= limit:\n','	case budget.Source == jetstream.BudgetServerStore+"s" || budget.Committed <= limit:\n',EP,FORCE),
('wants-more-than-is-reserved',SC,'budget.Committed <= limit:\n','budget.Committed < limit:\n',EP,FORCE),
('holds-a-limit-of-none',SC,'	if !reads || limit == 0 {\n','	if !reads {\n',EP,FORCE),
('asks-the-broker-of-every-change',SC,'	if judged.moved(brokerLimitSetting) {\n','	if judged.base != nil {\n',EP,FORCE),
('asks-for-a-role-nobody-gives-up',SC,'judged.is.Profile(e.id).Roles.Has))','nil))',EP,FORCE),
('an-unread-broker-is-fine',SC,'	case err != nil:\n		return undecided(err)\n	case budget.Source','	case err != nil:\n		return nil\n	case budget.Source',EP,FORCE),
('keeps-a-role-it-has',ST,'		if keeps != nil && keeps(role) {\n			continue\n		}\n','',EP,FORCE),
# Along with a restart, or not.
('another-mode-for-the-second',SC,'	case t.again:\n		t.order.Mode','	case t.again && t.before.Mode == "none":\n		t.order.Mode',EP,ALONG),
('asks-the-fleet-again',SC,'	if t.again || c.Force {\n','	if c.Force {\n',EP,ALONG),
('changes-one-that-stops',SC,'	case t.before != nil && t.before.Reason == coord.AwayStop:\n		return none, ErrNodeStopping // A restart would have it come back, which this doesn\'t ask for.\n','',EP,ALONG),
('knows-the-last-alone',SC,'	settings, err := config.SettingsBetween(proven.Text(), judged.text)\n','	settings, err := config.SettingsBetween(append(proven.Text()[:0:0], judged.base...), judged.text)\n',EP,ALONG),
('waits-where-it-was-not-to',SC,'Mode: e.askedMode, Now: c.Now, Force','Mode: e.askedMode, Force',EP,ALONG),
# One that can't be made.
('stays-on-the-record',NO,'	if err := last(); err != nil {\n		e.away.takeBack(entry, t.before)\n','	if err := last(); err != nil {\n',EP,AFTER),
('stays-in-the-mode',NO,'		e.asksModeOf(ctx, t.before)\n		return coord.NodeAway{}, err\n','		return coord.NodeAway{}, err\n',EP,AFTER),
('forgets-the-mode-before',NO,'	if before != nil && before.Reason == coord.AwayRestart {\n		mode = ','	if before != nil && before.Reason == coord.AwayStop {\n		mode = ',EP,AFTER),
('takes-back-the-drain-too',AW,'		if before == nil {\n			return nil\n		}\n		back := *before\n','		if before != nil || says != nil {\n			return nil\n		}\n		back := *before\n',EP,AFTER),
('says-another-reason',SC,'	case errors.Is(err, settingsfile.ErrEdited):\n		return &SettingsRefusal{Code: SettingsEdited}\n','',EP,AFTER),
# Through any other.
('changes-its-own',SC,'	reply, err := f.passOn(ctx, node, changeRequest(c))\n	switch {\n','	if own, failed := f.e.changeSettings(ctx, c, f.e.id); failed == nil {\n		return f.changed(node, own), nil\n	}\n	reply, err := f.passOn(ctx, node, changeRequest(c))\n	switch {\n',EP,OTHER),
('answers-without-the-restart',SC,'	out.entry = reply.Entry\n	return f.changed(node, out), nil\n','	return f.changed(node, out), nil\n',EP,OTHER),
('one-that-is-down-restarts',DN,'change: n.changeSettings}','change: func(context.Context, SettingsChange, string) (settingsOutcome, error) { return settingsOutcome{}, nil }}',EP,OTHER),
('says-only-that-it-failed',FN,'	case errors.As(err, &persons):\n','	case errors.As(err, &persons) && reply.Code == "none":\n',EP,OTHER),
('hears-only-that-it-failed',FN,'	case r.Code == nodeCodeSettingsPerson && len(r.Moves) > 0:\n		return &PersonOnly{Moves: r.Moves}\n','',EP,OTHER),
('loses-that-it-moved',FN,'	nodeCodeSettingsMoved:  ErrSettingsMoved,\n','',EP,OTHER),
('sends-no-tag',SC,'Patch: c.Patch, Base: c.Base, Check','Patch: c.Patch, Check',EP,CROSS),
('sends-a-check-as-a-change',SC,'Check: c.Check, Trusted: c.Trusted}\n	return req','Trusted: c.Trusted}\n	return req',EP,CROSS),
('hears-no-trust',SC,'out.Patch, out.Base, out.Check, out.Trusted = what.Patch, what.Base, what.Check, what.Trusted','out.Patch, out.Base, out.Check = what.Patch, what.Base, what.Check',EP,CROSS),
('hears-no-hurry',SC,'	out := SettingsChange{Now: order.Now, Force: order.Force, By: order.By}\n','	out := SettingsChange{Force: order.Force, By: order.By}\n',EP,CROSS),
('is-an-order-of-its-own',SC,'const nodeChangesSettings NodeOp = "change"','const nodeChangesSettings NodeOp = "restart"',EP,CROSS),
# What it brings.
('calls-each-one-the-fleets',SC,'		func(m config.SettingMove) bool { return !config.FleetWide(m.Path) })\n','		func(m config.SettingMove) bool { return m.Path == "" })\n',EP,BRINGS),
('tells-a-node-that-is-alone',SC,'		if len(names) == 0 {\n			return out\n		}\n','',EP,BRINGS),
('passes-over-a-stopped-one',SC,'		names = append(names, slices.Sorted(maps.Keys(all.stopped))...)\n','',EP,BRINGS),
('names-itself',SC,'		names = slices.DeleteFunc(names, func(node string) bool { return node == e.id })\n','',EP,BRINGS),
('forgets-what-was-so',SC,'		held = BootstrapWarnings(judged.was)\n','		held = nil\n',EP,BRINGS),
# The tag.
('a-tag-of-the-moment',NS,'	sum := sha256.Sum256(whole)\n','	sum := sha256.Sum256(append(whole, fmt.Sprintf("%p", new([64]byte))...))\n',EP,TAG),
('a-tag-of-the-file-alone',NS,'	whole, err := json.Marshal(s)\n','	whole, err := json.Marshal(s.Settings)\n',EP,TAG),
# The route.
('reads-a-patch-into-floats',AC,'	out.change.Patch = sent.Settings\n','	out.change.Patch, _ = json.Marshal(func() (floats map[string]any) { _ = json.Unmarshal(sent.Settings, &floats); return }())\n',AP,REACH),
('changes-for-a-check',AC,'			&out.change.Check},\n','			new(bool)},\n',AP,REACH),
('waits-where-it-was-told-not-to',AC,'leave it out to wait", &out.change.Now},','leave it out to wait", new(bool)},',AP,REACH),
('tags-with-the-quotes',AC,"	return tag, true\n","	return header, true\n",AP,REACH),
('accepts-for-nothing',AC,'	if out.Away != nil {\n		status = http.StatusAccepted\n	}\n','	if err == nil {\n		status = http.StatusAccepted\n	}\n',AP,REACH),
('records-a-check',AC,'	if !change.Check && (err != nil || out.Away != nil) {\n','	if err != nil || len(out.Moves) > 0 {\n',AP,REACH),
('records-no-settings',AC,'			Settings: settings, Now: change.Now, Force: change.Force}, err, refusal)\n','			Now: change.Now, Force: change.Force}, err, refusal)\n',AP,REACH),
('kept-by-a-cache',AC,'func (a *App) changeNodeSettings(w http.ResponseWriter, r *http.Request) {\n	w.Header().Set("Cache-Control", "no-store")\n','func (a *App) changeNodeSettings(w http.ResponseWriter, r *http.Request) {\n',AP,REACH),
('takes-any-word-for-false',RQ,'	FailWithFields(w, http.StatusBadRequest, CodeInvalidQuery, Detail{\n		"detail": name + " must be true or false, given once",\n		"hint":   hint,\n	})\n	return false, false\n','	return false, true\n',AP,SAYS),
('takes-the-first-of-two',RQ,'	if len(values) == 1 {\n','	if len(values) > 0 {\n',AP,SAYS),
('ignores-another-key',AC,'	err = httpjson.DecodeStrict(body, &sent)\n','	err = json.Unmarshal(body, &sent)\n',AP,SAYS),
('takes-null-for-nothing',AC,'err != nil || out.patch == nil {','err != nil {',AP,SAYS),
('reads-any-size',AC,'httpjson.ReadBody(w, r, settingsChangeMax)','httpjson.ReadBody(w, r, settingsChangeMax<<4)',AP,SAYS),
('takes-two-tags',AC,'	if tag == "" || strings.ContainsAny(tag, "\\", \\t") {\n','	if tag == "" {\n',AP,SAYS),
('takes-an-empty-tag',AC,'	if tag == "" || strings.ContainsAny(tag, "\\", \\t") {\n','	if strings.ContainsAny(tag, "\\", \\t") {\n',AP,SAYS),
('takes-any-patch',RQ,'slices.Contains(patchTypes, strings.ToLower(media))','slices.Contains(patchTypes, strings.ToLower(media)) || strings.HasSuffix(media, "+json")',AP,SAYS),
('needs-no-second-name',AC,'	if out.node, ok = nodeConfirmed(w, r); !ok {\n		return out, false\n	}\n','	if out.node, ok = r.PathValue("node"), true; !ok {\n		return out, false\n	}\n',AP,SAYS),
('names-no-setting-of-a-procedure',AC,'			"settings": settingPaths(steps.Moves),\n','',AP,REFUSAL),
('says-no-problems',AC,'"problems": invalid.Problems,\n','\n',AP,REFUSAL),
('hands-nothing-over',AC,'		if byHand {\n','		if byHand && patch == nil {\n',AP,REFUSAL),
('hands-it-over-always',AC,'		if byHand {\n','		if byHand || patch != nil {\n',AP,REFUSAL),
('an-undecided-one-is-refused',AC,'		if code == httpjson.CodeNodeSettingsUndecided {\n','		if code == "" {\n',AP,REFUSAL),
('offers-to-force-it',AC,"	case errors.As(err, &fails):\n		// NOTHING FORCES A NODE TO START WITH A FILE IT CAN'T START WITH, so nobody is offered to.\n		return conflict(httpjson.CodeNodeWouldNotStart, httpjson.Detail{\"detail\": fails.Why(),\n","	case errors.As(err, &fails):\n		return conflict(httpjson.CodeNodeWouldNotStart, httpjson.Detail{\"detail\": fails.Why(), \"actions\": []string{\"force\"},\n",AP,REFUSAL),
('a-failure-is-a-refusal',AN,'refusal.Code != "" && refusal.Status != http.StatusInternalServerError:','refusal.Code != "":',AP,REFUSAL),
('records-a-refused-check',AC,'	if !change.Check && (err != nil || out.Away != nil) {\n','	if err != nil || !change.Check && out.Away != nil {\n',AP,REFUSAL),
('no-tag-on-the-answer',AS,'		w.Header().Set("ETag", tag)\n','',AP,TAGGED),
('the-same-again',AS,'		if httpjson.NoneMatch(r.Header.Get("If-None-Match"), tag) {\n','		if httpjson.NoneMatch(r.Header.Get("If-None-Match"), "") {\n',AP,TAGGED),
('spares-any-tag',AS,'		if httpjson.NoneMatch(r.Header.Get("If-None-Match"), tag) {\n','		if r.Header.Get("If-None-Match") != "" {\n',AP,TAGGED),
('a-cache-keeps-the-settings',AS,'	w.Header().Set("Cache-Control", "no-store")\n','',AP,TAGGED),
('says-nothing-of-the-restart',KA,'then restarts with the changed file.','then takes the changed file.',AP,ASK),
('says-nothing-of-the-way-back',KA,"		Note: \"A node that isn't at work with it within 10 minutes goes back to the file it had.\"},\n",'		Note: "A node takes a while."},\n',AP,ASK),
('is-asked-for-no-check',AA,'		return authz.Policy{Action: authz.ActionFleetOperate}.Checked()\n','		return authz.Policy{Action: authz.ActionFleetOperate}\n',AP,ASK),
('trusts-whoever-operates',AC,'	change.Trusted = trusted.Allowed\n','	change.Trusted = true\n',AP,WHO),
('trusts-a-check',AC,'	change.Trusted = trusted.Allowed\n','	change.Trusted = trusted.Allowed || change.Check\n',AP,WHO),
('refuses-without-naming',AC,'	fields["settings"] = paths\n','',AP,WHO),
('tells-a-model-the-same',AC,'		fields["detail"] = authz.AssistNeverSentence(authz.ActionFleetTrust)\n','		fields["detail"] = "no"\n',AP,WHO),
('a-tokens-to-change',AZ,'	ActionFleetTrust: {class: ClassAdmin, humanOnly: true, recency: iam.RecencyStepUp,\n		presence: PresenceRequired, assist: AssistApprove},\n','	ActionFleetTrust: {class: ClassAdmin, humanOnly: true, recency: iam.RecencyStepUp, assist: AssistApprove},\n',ZP,HOLDS),
('a-seats-to-change',AZ,'	ActionFleetTrust: {class: ClassAdmin, humanOnly: true, recency','	ActionFleetTrust: {class: ClassAdmin, recency',ZP,HOLDS),
('ask-crewlets-to-change',AZ,"		ActionFleetTrust: {\"who gets in to a node and what it trusts holds Crewlet's own AI in, so the \" +\n			\"assistant changing it would be that AI deciding about itself\", tellTrust},\n",'',ZP,HOLDS),
# The command.
('sends-every-value-as-text',XF,'		if json.Valid([]byte(text)) {\n','		if text == "" {\n',XP,TYPED),
('sends-a-check-for-a-change',XF,'authz.DryRunQuery: check, "now"','authz.DryRunQuery: false, "now"',XP,TYPED),
('drops-force',XF,'"now": now, "force": force}','"now": now}',XP,TYPED),
('prints-what-was-so',XF,'		if warning.Introduced {\n','		if warning.Message != "" {\n',XP,TYPED),
('says-a-check-restarts',XF,'	if check || says.Away == nil {\n','	if says.Away == nil && !check {\n',XP,TYPED),
('says-that-nothing-restarts',XF,'	if !says.Changed {\n','	if !says.Changed && check {\n',XP,TYPED),
('takes-an-empty-name',XF,'			case name == "":\n','			case name == "" && i > 9:\n',XP,NONE),
('takes-the-last-of-two',XF,'			case given && (last || !block):\n','			case given && !block && !last:\n',XP,NONE),
('sends-nothing',XF,'	case node == "" || len(settings) == 0:\n','	case node == "":\n',XP,NONE),
('ignores-one-behind-a-flag',XF,'	case typed != nil && slices.ContainsFunc(typed.Args(), givesSetting):\n','	case len(settings) > 99 && slices.ContainsFunc(typed.Args(), givesSetting):\n',XP,NONE),
('gives-nothing-to-write',XF,'	if change.Give != "" {\n','	if change.Give == "none" {\n',XP,HAND),
('gives-nothing-to-take-out',XF,'	if len(change.Remove) > 0 {\n','	if len(change.Remove) > 99 {\n',XP,HAND),
('says-a-check-is-unknown',XF,'		if !check && errors.As(err, &lost) {\n','		if errors.As(err, &lost) {\n',XP,HAND),
('never-says-unknown',XF,'		if !check && errors.As(err, &lost) {\n','		if check && errors.As(err, &lost) {\n',XP,HAND),
('ends-as-it-is-back',XF,'		case err == nil && now.Change.State == settingsfile.ChangeKept:\n','		case err == nil && (now.Change.State == settingsfile.ChangeKept || !now.Change.settled()):\n',XP,WAITS),
('put-back-is-made',XF,'			return errors.New(now.Change.became())\n','			fmt.Fprintln(stdout, now.Change.became())\n			return nil\n',XP,WAITS),
('asks-on-for-good',XF,'		case err == nil && now.Change == nil:\n			return fmt.Errorf("%s says nothing of the change any more", node)\n','		case err == nil && now.Change == nil:\n',XP,WAITS),
('forgets-the-mode-it-runs-in',MA,'opts.AskedMode = recorder, nextStart, nodeMode, asked','opts.AskedMode = recorder, nextStart, nodeMode, ""\n			_ = asked',XP,NODE),
('checks-the-file-it-has',MA,'cmp.Or(file, *flags.cfg.bootstrap)','cmp.Or(*flags.cfg.bootstrap, file)',XP,NODE),
('answers-before-it-is-at-work',XF,'	return followChange(context.Background(), client, *says.Away, followEvery, stdout)\n','	return nil\n',XP,NODE),
]
