"""breaks of a schedule's skipped fires read as one row, each expected red."""
H='internal/usage/schedulehistory.go'; Q='internal/api/queries/scheduleruns.go'; U='./internal/usage'; A='./internal/api/queries'
def broken(s,old,new): return s.replace(old,new) if s.count(old)==1 else None
WE='TestAWeekendsMissesAreOneRowASchedule'; EN='TestWhatEndsAFold'; PG='TestAFoldAtThePagesEndIsCountedWhole'
CN='TestAFoldIsCountedToWhereItEnds'
BREAKS=[
('any-schedules-neighbour',H,'		 WHERE n.scope_type = r.scope_type AND n.scope_id = r.scope_id AND n.name = r.name\n','		 WHERE 1 = 1\n',U,WE),
('by-when-recorded',H,'"scheduled_at DESC, fired_at DESC, node DESC, target DESC"\n		args','"fired_at DESC, scheduled_at DESC, node DESC, target DESC"\n		args',U,WE+'|'+EN),
('companys-by-when-recorded',H,'"scheduled_at DESC, fired_at DESC, node DESC, scope_type DESC, "+','"fired_at DESC, scheduled_at DESC, node DESC, scope_type DESC, "+',U,WE),
('a-run-ends-nothing',H,'AND (n.target = r.target OR n.outcome <> r.outcome)','AND n.target = r.target AND n.outcome = r.outcome',U,EN),
('any-runner-folds',H,'AND (n.target = r.target OR n.outcome <> r.outcome)','',U,EN),
('runs-fold',H,'r.outcome IN ` + skippedOutcomesSQL + ` AND r.outcome','r.outcome',U,EN),
('two-nodes-are-two-rows',H,'n.scheduled_at > r.scheduled_at OR n.fired_at > r.fired_at OR','n.scheduled_at > r.scheduled_at OR 1 = 0 AND',U,EN),
('two-nodes-count-twice',H,'COUNT(DISTINCT scheduled_at)','COUNT(*)',U,EN),
('counted-as-one',H,'	row.Since = store.DecodeTime(since)\n','	row.Count = 1\n',U,PG),
('since-the-last',H,'MIN(scheduled_at)','MAX(scheduled_at)',U,PG),
('counted-past-its-end',H,'	if ended {\n','	if ended && false {\n',U,CN+'|'+EN),
('counted-for-every-runner',H,'AND target = ? AND outcome = ?','AND target >= substr(?, 9) AND outcome = ?',U,CN),
('ended-by-any-runners-skip',H,'AND name = ? AND outcome <> ? AND ` + olderSQL','AND name = ? AND outcome >= substr(?, 99) AND ` + olderSQL',U,CN),
('held-not-folded',H,"'skipped_held')`","'skipped_hold')`",U,'TestEverySkipOfTheLedgerFolds'),
('no-bytes-bound',H,'			if !held.TakeEncoded(row) {\n','			if held == nil {\n',U,'TestAPageOfHistoryEndsAtItsBytes'),
('no-more-said',H,'				more = true\n				return nil\n			}\n			row, err','				return nil\n			}\n			row, err',U,PG),
('scope-type-dropped',H,'where, order = "scope_type = ? AND scope_id','where, order = "(scope_type = ? OR 1 = 1) AND scope_id',U,'TestAScheduleHistoryIsOneSchedules'),
('count-unsaid',Q,'		if run.Count > 1 {\n','		if run.Count > 1000 {\n',A,'TestMissesInARowAreOneRowOfBothAnswers'),
('count-always-said',Q,'		if run.Count > 1 {\n','		if run.Count > 0 {\n',A,'TestMissesInARowAreOneRowOfBothAnswers'),
]
