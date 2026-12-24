"""breaks of a schedule's skipped fires read as one row, each expected red."""
H='internal/usage/schedulehistory.go'; Q='internal/api/queries/scheduleruns.go'; U='./internal/usage'; A='./internal/api/queries'
def broken(s,old,new): return s.replace(old,new) if s.count(old)==1 else None
WE='TestAWeekendsMissesAreOneRowASchedule'; EN='TestWhatEndsAFold'; PG='TestAFoldAtThePagesEndIsCountedWhole'
CN='TestAFoldIsCountedToWhereItEnds'; NO='TestTheCompanysHistoryMissesNoSchedule'; PL='TestAPageOfHistoryStepsBySeeks'
SAME='l.scopeType == at.scopeType && l.scopeID == at.scopeID && l.name == at.name &&\n			l.outcome != at.outcome'
BREAKS=[
('ended-by-another-schedule',H,SAME,'l.outcome != at.outcome',U,WE+'|'+EN),
('ended-by-any-runners-skip',H,'			l.outcome != at.outcome && (','			(l.outcome != at.outcome || l.target != at.target) && (',U,CN+'|'+EN),
('ended-by-nothing',H,'			l.outcome != at.outcome && (','			l.outcome == "" && (',U,EN),
('ended-by-the-oldest',H,'end == nil || l.older(*end) > 0','end == nil || l.older(*end) < 0',U,EN+'|'+WE),
('by-when-recorded',H,'cmp.Or(cmp.Compare(l.due, m.due), cmp.Compare(l.fired, m.fired),','cmp.Or(cmp.Compare(l.fired, m.fired), cmp.Compare(l.due, m.due),',U,WE+'|'+EN),
('oldest-line-first',H,'lines[i].older(lines[newest]) > 0','lines[i].older(lines[newest]) < 0',U,WE),
('runs-fold',H,"	if !strings.Contains(skippedOutcomesSQL, \"'\"+at.outcome+\"'\") {",'	if at.outcome == "" {',U,EN),
('nothing-folds',H,"	if !strings.Contains(skippedOutcomesSQL, \"'\"+at.outcome+\"'\") {",'	if at.outcome != "" {',U,WE),
('two-nodes-count-twice',H,'COUNT(DISTINCT scheduled_at)','COUNT(*)',U,EN),
('since-the-last',H,'MIN(scheduled_at)','MAX(scheduled_at)',U,PG),
('counted-past-its-end',H,'		count, args = count+lineNewerSQL, append(args, at.before(*end)...)\n','		_ = lineNewerSQL\n',U,CN+'|'+EN),
('goes-on-inside-the-fold',H,'append(at.identity(), at.before(*end)...))','append(at.identity(), at.before(at)...))',U,WE+'|'+EN),
('one-step-a-line',H,'same >= len(named); same-- {','same >= len(is)-1; same-- {',U,NO),
('never-the-next-scope',H,'same >= len(named); same-- {','same > len(named); same-- {',U,NO),
('the-company-for-a-schedule',H,'		lines, err := h.lines(ctx, named)\n','		lines, err := h.lines(ctx, nil)\n',U,'TestAScheduleHistoryIsOneSchedules'),
('part-of-a-name',H,'	case parts < len(named):','	case parts < 0:',U,'TestAScheduleHistoryIsOneSchedules'),
('held-not-folded',H,"'skipped_held')`","'skipped_hold')`",U,'TestEverySkipOfTheLedgerFolds'),
('no-bytes-bound',H,'			if !held.TakeEncoded(row) {\n','			if held == nil {\n',U,'TestAPageOfHistoryEndsAtItsBytes'),
('no-more-said',H,'			if len(out) == q.Limit {\n				more = true\n','			if len(out) == q.Limit {\n',U,PG),
('any-index',H,'` INDEXED BY usage_schedule_runs_line_idx `','` `',U,PL),
('index-by-due-first','internal/store/schema/replicated/0257_a_history_is_read_by_when_a_fire_was_due.sql','(scope_type, scope_id, name, outcome, target, scheduled_at, fired_at, node)','(scheduled_at, scope_type, scope_id, name, outcome, target, fired_at, node)',U,PL),
('count-unsaid',Q,'		if run.Count > 1 {\n','		if run.Count > 1000 {\n',A,'TestMissesInARowAreOneRowOfBothAnswers'),
('count-always-said',Q,'		if run.Count > 1 {\n','		if run.Count > 0 {\n',A,'TestMissesInARowAreOneRowOfBothAnswers'),
]
