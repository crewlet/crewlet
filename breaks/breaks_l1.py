# The line brings the program: the script, what a node gives, its two routes, the command's flag, the note helpers.
NP, API, EN, CLI, EX = "./internal/nodeprogram/", "./internal/api/", "./internal/engine/", "./cmd/crewlet/", "./internal/sandbox/executor/"
SH, GO, JP, AU, EJ, EP, CJ, NH = ("internal/nodeprogram/join.sh", "internal/nodeprogram/nodeprogram.go", "internal/api/joinprograms.go", "internal/api/auth/auth.go", "internal/engine/nodejoin.go",
                                  "internal/engine/nodejoinprogram.go", "cmd/crewlet/join.go", "internal/sandbox/executor/notehelper_find.go")
MAKES, ROOT, AGAIN, CANNOT, ONLY, SAYS, HALF, HTTP = ("TestALineMakesAServerOfAMachine", "TestAsRootCrewletGetsAUserOfItsOwn", "TestTheLineRunAgainDoesWhatIsLeft", "TestAMachineThatCannotJoinIsLeftAsItWas",
    "TestOnlyWhatTheCompanyRunsIsRun", "TestItSaysWhatIsLeftToDo", "TestHalfAScriptDoesNothing", "TestALineOverHTTPRunsNoOtherScript")
LONG, GIVES, GETS, FEW, INSTALLS = "TestTheLineIsAsLongAsItHasToBe", "TestANodeGivesWhatItRuns", "TestANewServerGetsCrewletFromTheCompany", "TestAFewProgramsAreSentAtOnce", "TestALineInstallsWhatThisNodeRuns"
EM, SMALL = "internal/engine/nodejoinmemory.go", "TestAServerTooSmallForTheAgentsHearsSoAsItAsks"
PLACE = "TestAReleaseThatWouldNotStartTakesNoPlace"
BREAKS = [
 # as an ordinary user
 ("the lingering is left out", SH, 'loginctl enable-linger "$user" 2>/dev/null || ', '', NP, MAKES),
 ("the system's systemd is told", SH, 'ctl() { systemctl --user "$@"; }', 'ctl() { systemctl "$@"; }', NP, MAKES),
 ("the PATH is left out", SH, '''	printf 'Environment=%s\\n' "$(word "PATH=$home/.local/bin:$PATH")"\n''', '', NP, MAKES),
 ("the proxy is left out", SH, "grep -i '^\\(https", "grep -i '^\\(ftps", NP, MAKES),
 ("a percent is systemd's", SH, "; s/%/%%/g'", "'", NP, MAKES),
 ("a stop is for every program", SH, "KillMode=mixed", "KillMode=control-group", NP, MAKES),
 ("no settings are asked for", SH, '-dir "$dir" -installed', '-dir "$dir"', NP, MAKES),
 # as root
 ("root gets the program", SH, "until mine curl", "until curl", NP, ROOT),
 ("root joins", SH, 'mine "$bin/crewlet" join', '"$bin/crewlet" join', NP, ROOT),
 ("root runs it", SH, '"User=crewlet" multi-user.target', '"" multi-user.target', NP, ROOT),
 ("the user is made each time", SH, "if ! id crewlet >/dev/null 2>&1; then", "if true; then", NP, ROOT),
 ("root writes in its directory", SH, 'mine mkdir -p "$bin"', 'mkdir -p "$bin"', NP, ROOT),
 ("root moves the program", SH, 'mine mv -f', 'mv -f', NP, ROOT),
 ("the programs lie with the data", SH, 'dir=/var/lib/crewlet bin=/opt/crewlet/bin', 'dir=/var/lib/crewlet bin=/var/lib/crewlet/bin', NP, ROOT),
 ("the programs have no label", SH, ' && command -v restorecon >/dev/null; then restorecon "$bin"; fi', '; then :; fi', NP, ROOT),
 ("root makes the directory of the programs", SH, '-m 755 "${bin%/*}"', '-m 755 "${bin%/*}" "$bin"', NP, ROOT),
 # again
 ("every program is got each time", SH, '	if [ "$(sum "$bin/$1")" = "$2" ]; then return; fi\n', '', NP, AGAIN),
 ("it joins each time", SH, '	if [ ! -e "$dir/crewlet.yaml" ]; then\n		mine', '	if true; then\n		mine', NP, AGAIN),
 ("another program only starts it", SH, '	changed=yes\n}', '}', NP, AGAIN),
 ("another unit only starts it", SH, '		changed=yes\n	fi\n', '	fi\n', NP, AGAIN),
 ("it is started over each time", SH, 'if [ "$changed" = yes ]; then ctl', 'if [ "$changed" != never ]; then ctl', NP, AGAIN),
 # what can't join
 ("another processor is taken", SH, ' || [ "$(uname -m)" != "$machine" ]', '', NP, CANNOT),
 ("another system is taken", SH, '[ "$(uname -s)" != Linux ] || ', '', NP, CANNOT),
 ("one without the C library is taken", SH, 'if [ -n "$loader" ] && [ ! -e "$loader" ]; then', 'if false; then', NP, CANNOT),
 ("another node's settings are taken", SH, 'if [ -e "$dir/crewlet.yaml" ] && ! grep', 'if false && ! grep', NP, CANNOT),
 ("another node's unit is taken", SH, 'if [ -e "$at" ] && ! grep', 'if false && ! grep', NP, CANNOT),
 ("anything is a code", SH, '*[!0-9a-z-]* | -* | *-) code= ;;', '-* | *-) code= ;;', NP, CANNOT),
 ("half a code is one", SH, '*[!0-9a-z-]* | -* | *-) code= ;;', '*[!0-9a-z-]* | -*) code= ;;', NP, CANNOT),
 # what came
 ("whatever came is run", SH, 'if [ "$(sum "$bin/$1.new")" != "$2" ]; then', 'if false; then', NP, ONLY),
 ("it gives up at once", SH, '[ "$tries" -ge 10 ]; then die "$address', '[ "$tries" -ge 1 ]; then die "$address', NP, ONLY),
 ("it asks for ever", SH, '[ "$tries" -ge 10 ]; then die "$address', '[ "$tries" -ge 1000 ]; then die "$address', NP, ONLY),
 # what it says
 ("it runs before it is up", SH, 'until [ -e "$dir/node.db.started" ]; do', 'until true; do', NP, SAYS),
 ("that it stops is kept quiet", SH, 'if [ "$stays" = no ]; then', 'if false; then', NP, SAYS),
 ("an administrator's yes isn't seen", SH, '[ -e "/var/lib/systemd/linger/$user" ] || ', '', NP, SAYS),
 ("without systemd all is well", SH, 'then die "Nothing here', 'then say "Nothing here', NP, SAYS),
 ("half of it does something", SH, 'main() {\n	code=', 'mkdir -p "$HOME/crewlet"\nmain() {\n	code=', NP, HALF),
 # the line and the programs
 ("over http the script is anybody's", GO, 'strings.HasPrefix(address, "https://")', 'strings.HasPrefix(address, "http")', NP, LONG + "|" + HTTP),
 ("another script is run", GO, "| sha256sum -c && sh", "| sha256sum -c; sh", NP, HTTP),
 ("the address is several words", GO, "at := shellword.Word(address + ScriptPath)", "at := address + ScriptPath", NP, LONG),
 ("what is installed now is given", GO, "			return io.NewSectionReader(is.from, 0, is.size), is.size, nil", "			now, _ := os.Open(is.from.Name())\n			return io.NewSectionReader(now, 0, is.size), is.size, nil", NP, GIVES),
 ("one reader has it", GO, "			return io.NewSectionReader(is.from, 0, is.size), is.size, nil", "			_, _ = is.from.Seek(0, io.SeekCurrent)\n			return is.from, is.size, nil", NP, GIVES),
 ("a name is enough", GO, "if is.sum == sum {", "if is.sum == sum || is.name == sum {", NP, GIVES),
 ("a missing helper is left out", GO, "if err = p.add(name, path); err != nil {", "if err = p.add(name, path); err != nil && i == 0 {", NP, "TestOnlyAProgramOfLinuxIsGiven"),
 # the routes
 ("the script takes a token", AU, "	nodeprogram.ScriptPath: {},\n", "	nodeprogram.ScriptPath + \"/\": {},\n", API, GETS),
 ("it is compressed for everybody", JP, "if pagepolicy.AcceptsGzip(r.Header) {", "if pagepolicy.AcceptsGzip(r.Header) || id != \"\" {", API, GETS),
 ("nobody gets it compressed", JP, "if pagepolicy.AcceptsGzip(r.Header) {", "if pagepolicy.AcceptsGzip(r.Header) && id == \"\" {", API, GETS),
 ("a refusal is a 200", JP, "httpjson.FailWith(w, http.StatusNotFound,", "httpjson.FailWith(w, http.StatusOK,", API, GETS),
 ("the script is kept in between", JP, "	w.Header().Set(\"Content-Length\", strconv.Itoa(len(script)))\n	w.Header().Set(\"Cache-Control\", \"no-store\")\n", "	w.Header().Set(\"Content-Length\", strconv.Itoa(len(script)))\n", API, GETS),
 ("one more is sent", JP, "maxJoinPrograms = 4", "maxJoinPrograms = 5", API, FEW),
 ("a place is never free again", JP, "defer func() { <-sending }()", "defer func() {}()", API, FEW),
 # the engine
 ("the line is for who has Crewlet", EJ, "made.Command, made.Installs = programs.Line(made.Address, made.Code), programs.Machine", "made.Installs = programs.Machine", EN, INSTALLS),
 ("it names no processor", EJ, "made.Command, made.Installs = programs.Line(made.Address, made.Code), programs.Machine", "made.Command = programs.Line(made.Address, made.Code)", EN, INSTALLS),
 ("anybody gets a program", EP, "if _, err := j.read(ctx, id); err != nil {", "if _, err := j.read(ctx, id); err != nil && id == \"\" {", EN, INSTALLS),
 ("another release's is a code that is over", EP, "	return programs.Program(sum)\n", "	from, size, err := programs.Program(sum)\n	if err != nil {\n		err = ErrNoJoin\n	}\n	return from, size, err\n", EN, INSTALLS),
 # the command and the helpers
 ("how to start it is said to both", CJ, "	if !j.installed {\n", "	if j.installed || !j.installed {\n", CLI, "TestHowToStartAServerIsSaidToWhoeverHasTo"),
 ("nobody is told how to start it", CJ, "	if !j.installed {\n", "	if j.installed && j.dir == \"\" {\n", CLI, "TestHowToStartAServerIsSaidToWhoeverHasTo"),
 ("this host's helper alone is given", NH, "range helperbuild.ForHost(runtime.GOOS, runtime.GOARCH) {\n		path", "range helperbuild.ForHost(runtime.GOOS, runtime.GOARCH)[:1] {\n		path", EX, "TestAnotherServerIsGivenEveryNoteHelper"),
 ("a missing one is left out", NH, "		path, _, err := findNoteHelper(p, noteHelperSearch())\n		if err != nil {\n			return nil, err\n		}\n", "		path, _, err := findNoteHelper(p, noteHelperSearch())\n		if err != nil {\n			continue\n		}\n", EX, "TestAnotherServerIsGivenEveryNoteHelper"),
 # a machine that is too small
 ("no memory is judged", EJ, "		err = j.e.holdsCompany(settings, said.Machine)", "		_ = j.e.holdsCompany(settings, said.Machine)", EN, SMALL),
 ("one that couldn't tell is judged", EM, "if is.Memory == 0 || c == nil", "if c == nil", EN, SMALL),
 ("the company's runs are left out", EM, "true, c.Config.HostRuns()", "true, nil", EN, SMALL),
 ("the parent process is left out", EM, "pageCacheSized(), true, c.Config", "pageCacheSized(), false, c.Config", EN, SMALL),
 ("a mebibyte short is enough", EM, "!fits(has)", "!fits(has + 1<<20)", EN, SMALL),
 ("it is told less than it takes", EM, "Needs: nodebudget.LeastMemory(fits)}", "Needs: nodebudget.LeastMemory(fits) - 1<<20}", EN, SMALL),
 ("a small one is the node's own failure", "internal/api/fleetjoins.go", "case tooSmall:", "case tooSmall && false:", API, "TestEveryRefusalOfAJoinIsAnsweredAndRecordedAsItIs"),
 # another release
 ("a new release takes the place unasked", SH, '''[ "$1" = crewlet ] && [ -e "$dir/crewlet.yaml" ]''', "false", NP, PLACE),
 ("it is asked as root", SH, 'said=$(mine "$bin/crewlet.new" run', 'said=$("$bin/crewlet.new" run', NP, PLACE),
 ("what it said is kept to oneself", SH, 'die "$said\nThe release', 'die "The release', NP, PLACE),
 ("it is asked before it can be run", SH, '-check 2>&1); then', '-check 2>&1) && false; then', NP, PLACE),
]
