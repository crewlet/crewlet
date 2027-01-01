"""Piece 8 of #2969, its first part: what a crashed process held is given back, one server's leases are in the KV, and it takes its file's lease time."""
NS, FL, PG, CO, KVF, MEM = ("internal/nodestart/nodestart.go", "internal/flock/flock.go", "internal/procgroup/identity.go", "internal/coord/coord.go", "internal/coord/kv/kv.go", "internal/coord/memory/memory.go")
LH, RUN, BA, SR, MAIN, EP, WS = ("internal/engine/lastholder.go", "internal/engine/run.go", "internal/engine/backends.go", "internal/config/settingrules.go", "cmd/crewlet/main.go", "internal/coord/kv/epochs.go",
  "internal/worklet/sequence.go")
NSP, FLP, PGP, KVP, MEP, EN, CF, CMD, WO = ("./internal/nodestart/", "./internal/flock/", "./internal/procgroup/", "./internal/coord/kv/", "./internal/coord/memory/", "./internal/engine/", "./internal/config/", "./cmd/crewlet/", "./internal/worklet/")
LOCK, NAMES, FILES, BOOT = "TestALastHolderIsGoneOnlyToWhoeverHasItsLock", "TestAFileThatNamesNoHolderIsSaid", "TestALockIsItsFilesWhateverStandsAtThePath", "TestABootIsNamedAsItsKernelNamesIt"
OWNED = "TestContract/read/list_owned_has_an_owners_single_holds_and_nobody_elses"
BACK, OTHERS, HANGS, WAY = ("TestWhatACrashedProcessHeldIsGivenBack", "TestOneLeaseThatStaysKeepsNoOther", "TestAStoreThatDoesntAnswerHoldsNoStartUp", "TestANodeStartsWithNothingOfItsLastProcessInItsWay")
ONBROKER, ATSTART, MEASURED = "TestASingleNodesLeasesAreOnTheStreamsOwnBroker", "TestASingleNodeTakesTheLeaseTimeInItsFileAtEachStart", "TestALeasesNumberIsTheFleetsTimeOnceItIsMeasured"
OWN, ENDS, LOST, MOVES = "TestANodeOnABrokerOfItsOwnHasLeasesHeldForWhatItsFileSays", "TestALeaseOfAShortenedTTLEndsWithItsOwnTime", "TestALostRecordDoesntResetALeasesNumber", "TestAProcedureIsPointedTo"
KILLED, SECOND = "TestAKilledNodeHasWhatItHeldAtOnce", "TestASecondWalkOnTheSameNodeIsRefused"
WHOM = 'if last.Process != "" && last.Process != process && (last.Gone || alone) {'
PAST = "\treturn int64(e.clock.NumberPast(uint64(max(last, 0)), stamped))\n"
OWNED_BY = "func(e entry) bool { return coord.HeldBy(e.value.Owner, owner) }"
BREAKS = [
  ("gone whatever lock it had", NS, "last.Lock == lock}", "(last.Lock == lock || true)}", NSP, LOCK),
  ("gone by the lock's path", NS, 'fmt.Sprintf("%s:%d:%d", boot, file.Dev, file.Ino)', 'fmt.Sprintf("%s:%s:%t", boot, k.files.store, file == nil)', NSP, LOCK),
  ("gone by what stands at the lock's path", NS, "k.lock.Stat()", "os.Stat(k.files.store + keeperSuffix)", NSP, LOCK),
  ("gone by the file alone, without the boot", NS, 'fmt.Sprintf("%s:%d:%d", boot, file.Dev, file.Ino)', 'fmt.Sprintf("%d:%d:%d", min(len(boot), 0), file.Dev, file.Ino)', NSP, LOCK),
  ("a file that names nobody is none", NS, 'return Holder{}, fmt.Errorf("nodestart: %s names no process: %w", path, err)', "return Holder{}, nil", NSP, NAMES),
  ("a file that stands is left as it is", NS, "\trecord := holderRecord{Process: process}\n", "\tif _, err := os.Stat(k.files.store + holderSuffix); err == nil {\n\t\treturn nil\n\t}\n\trecord := holderRecord{Process: process}\n", NSP, NAMES),
  ("a lock is what stands at its path", FL, "\treturn file.Stat()\n", "\treturn os.Stat(file.Name())\n", FLP, FILES),
  ("a boot's name is made up", PG, "func Boot() (string, error) { return bootID() }", 'func Boot() (string, error) {\n\tid, err := bootID()\n\treturn id + "0", err\n}', PGP, BOOT),
  ("a single hold isn't its process's, in the KV", KVF, OWNED_BY, "func(e entry) bool { return e.value.Owner == owner }", KVP, OWNED),
  ("whatever begins like a process is its, in the KV", KVF, OWNED_BY, "func(e entry) bool { return len(e.value.Owner) >= len(owner) && e.value.Owner[:len(owner)] == owner }", KVP, OWNED),
  ("a single hold isn't its process's", CO, "return owner == process || strings.HasPrefix(owner, process+holdSeparator)", "return owner == process || strings.HasPrefix(owner, process+holdSeparator+holdSeparator)", MEP, OWNED),
  ("whatever begins like a process is its", CO, "strings.HasPrefix(owner, process+holdSeparator)", "strings.HasPrefix(owner, process)", MEP, OWNED),
  ("nothing is given back", LH, WHOM, WHOM.replace("if last", "if false && last"), EN, BACK),
  ("its own name's alone is given back", LH, "\tfor i, lease := range held {\n", "\tfor i, lease := range held {\n\t\tif lease.Owner != process {\n\t\t\tcontinue\n\t\t}\n", EN, BACK),
  ("given back wherever it may be", LH, "(last.Gone || alone)", "(last.Gone || true)", EN, BACK),
  ("given back only where it has ended", LH, "(last.Gone || alone)", "last.Gone", EN, BACK),
  ("the process's that starts too", LH, "last.Process != process && ", "", EN, BACK),
  ("the file stays with the process before", LH, "if err := kept.Holds(process); err != nil {", "if err := error(nil); err != nil {", EN, BACK),
  ("the first that fails ends it", LH, ("all.SetLimit(releasesAtOnce)", "\t\t\treleased, err := leases.Release("), ("all.SetLimit(1)", "\t\t\tif errors.Join(failed...) != nil {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treleased, err := leases.Release("), EN, OTHERS),
  ("a lease that stays is no error", LH, "errors.Join(failed...)", "nil", EN, OTHERS),
  ("the start waits for as long as it may take", LH, "context.WithTimeout(ctx, lastHolderWait)", "context.WithTimeout(ctx, 240*lastHolderWait)", EN, HANGS),
  ("where the store failed the file stays with the process before", LH, "\t\tcase err != nil:\n\t\t\tlog.WarnContext(", "\t\tcase err != nil:\n\t\t\tif given >= 0 {\n\t\t\t\treturn\n\t\t\t}\n\t\t\tlog.WarnContext(", EN, HANGS),
  ("the engine gives nothing back as it is built", RUN, "\treleaseLastHolder(ctx, opts.Kept, backends.Coord, process, !clusteredStream(opts.Bootstrap))\n", "", EN, WAY),
  ("a node alone asks for the proof too", RUN, "process, !clusteredStream(opts.Bootstrap))", "process, false)", EN, WAY),
  ("a single node's leases are in its process", BA, ('\t"github.com/crewlet/crewlet/internal/coord/kv"\n', "\tout.Coord = held\n"), ('\t"github.com/crewlet/crewlet/internal/coord/kv"\n\t"github.com/crewlet/crewlet/internal/coord/memory"\n', "\tout.Coord = memory.New()\n"), EN, ONBROKER),
  ("a single node opens its leases as a fleet's", BA, "\theld, err := kv.Open(ctx, leases, js, stores.leases)\n", "\tstores.leases.Clustered = true\n\theld, err := kv.Open(ctx, leases, js, stores.leases)\n", EN, ATSTART),
  ("the leases' clock is never measured", BA, "func() (d, within time.Duration, ok bool) { return measured.Load().Offset() })\n\tif out.carrier", "func() (d, within time.Duration, ok bool) { return 0, 0, false })\n\tif out.carrier", EN, MEASURED),
  ("a node alone adopts the TTL", KVF, "\tif !cfg.Clustered {\n\t\tif leases, leaseFacts, err = ownLeaseTTL(", "\tif !cfg.Clustered && cfg.TTL == 0 {\n\t\tif leases, leaseFacts, err = ownLeaseTTL(", KVP, OWN),
  ("the bucket's age is lowered", KVF, "return max(in.age, want.TTL), marks,", "return want.TTL, marks,", KVP, OWN),
  ("a shorter TTL is said to nobody", KVF, "\t\t\t\tmarks[leaseTTLMark] = want.TTL.String()\n", "\t\t\t\tmarks[leaseTTLMark+\"s\"] = want.TTL.String()\n", KVP, OWN),
  ("a mark stays that no longer holds", KVF, "\t\t\tdelete(marks, leaseTTLMark)\n", "", KVP, OWN),
  ("what somebody else said of the bucket is lost", KVF, "maps.Copy(marks, in.metadata)", "maps.Copy(map[string]string{}, in.metadata)", KVP, OWN),
  ("the TTL in force is what reaps a record", KVF, "maxTTL:     leaseFacts.age,", "maxTTL:     inForce,", KVP, ENDS),
  ("a number counts on from the record alone", EP, PAST, "\treturn last + 1\n", KVP, LOST),
  ("a number goes by this node's clock until the fleet's is measured", EP, PAST, "\treturn int64(e.clock.NumberPast(uint64(max(last, 0)), stamped.Add(10*365*24*time.Hour)))\n", KVP, LOST),
  ("a number goes by no clock until the fleet's is measured", EP, PAST, "\treturn int64(e.clock.NumberPast(uint64(max(last, 0)), time.Time{}))\n", KVP, LOST),
  ("a number is by the time alone", EP, PAST, "\treturn int64(e.clock.NumberPast(0, stamped))\n", KVP, LOST),
  ("a lease's rule stands on a node alone", SR, '&& ownBroker(is, r):', '&& ownBroker(is, r) && path == "":', CF, MOVES),
  ("a leaf's broker is its own", SR, ' && len(joins) == 0', ' && len(joins) >= 0', CF, MOVES),
  ("a broker of others is a node's own", SR, "return kind == StreamEmbedded && ", 'return kind != "" && ', CF, MOVES),
  ("the engine isn't told who keeps its node", MAIN, "\t\t\topts.Kept = kept\n", "", CMD, KILLED),
  ("two walks of one process are one hold", WS, "func (w *Writer) claimOwner() string { return coord.HoldOf(w.process) }", "func (w *Writer) claimOwner() string { return w.process }", WO, SECOND),
]
