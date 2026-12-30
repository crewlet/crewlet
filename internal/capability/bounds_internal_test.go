package capability

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A DEFAULT TOOL LEVEL'S CHANGE IS TOLD. A server's default level is every
// unnamed tool's level, so a default moving from allow to approve is a
// change of what the seat may run without asking: the digest moves and
// exactly one tool-level line says so.
//
// Mutation: rebuild a server in toolServers without its Default and the two
// snapshots are one.
func TestADefaultToolLevelChangeIsTold(t *testing.T) {
	t.Parallel()
	server := func(level string) Snapshot {
		return bound(Snapshot{V: Version, MCP: []ToolServer{{Server: "sentry",
			Allow: []string{"list_issues"}, Default: level}}})
	}
	was, is := server(string(config.MCPToolAllow)), server(string(config.MCPToolApprove))
	if was.Digest() == is.Digest() {
		t.Fatal("a default level's change leaves the digest where it was")
	}
	changes := Diff(was, is)
	if len(changes) != 1 || changes[0].Kind != ChangeToolLevel ||
		!strings.Contains(changes[0].Line, "every other tool now needs a person's approval") {
		t.Fatalf("the change is told as %+v, want one tool-level line", changes)
	}
}

// largestSnapshot is every lane granted with lists and words far past what
// any company document holds: names and notes past their bounds, a scope of a
// thousand long entries with long labels in a three-byte script, as many
// connected modules as a company may have, hundreds of tool servers with
// hundreds of tools at each level, and more policies and setup steps than a
// company keeps, each at its longest.
func largestSnapshot(scopeTail string) Snapshot {
	long := func(prefix string, n int) string { return prefix + strings.Repeat("வ", n) }
	quoting := strings.Repeat(`"\`, 300)
	var keys []string
	permissions, names := map[string]string{}, map[string]string{}
	for i := range 40 { // as many as a module may name
		key := fmt.Sprintf("permission_%02d", i)
		keys = append(keys, key)
		permissions[key] = "write"
		names[key] = long("p", 40)
	}
	pending := strings.Join(func() []string {
		out := make([]string, 0, len(keys))
		for _, key := range keys {
			out = append(out, key+":write")
		}
		return out
	}(), ",")
	// Every grant there can be, each with a whole scope, and the words for them.
	var held []seataccess.Grant
	for i := range MaxGrants {
		g := seataccess.Grant{Permission: fmt.Sprintf("%s-%02d", long("grant", 190), i)}
		for j := range 1000 {
			g.Scope = append(g.Scope, fmt.Sprintf("%s-%04d", long("scope", 200), j))
		}
		held = append(held, g)
	}
	lines, more, digest := grantLines(nil, held)
	terms := &seataccess.GrantTerms{Refusal: long("r", 159), Permission: long("p", 159), Scope: long("s", 159)}
	granted := func(in *Integration) {
		in.Grants, in.GrantsMore, in.GrantsDigest, in.GrantTerms = lines, more, digest, terms
	}
	s := Snapshot{V: Version}
	for _, lane := range seataccess.Lanes() {
		in := Integration{Kind: string(lane.Kind()), Lane: string(lane), On: true,
			Level: long("level", 300), LevelName: long("name", 300), LevelNote: long("note", 2000),
			Tool: string(seataccess.ToolBuiltin), ScopeLabels: map[string]string{}}
		for i := range 1000 {
			entry := fmt.Sprintf("%s-%04d", long("scope", 200), i)
			if i == 999 {
				entry += scopeTail
			}
			in.Scope = append(in.Scope, entry)
			in.ScopeLabels[entry] = long("label", 400)
		}
		granted(&in)
		s.Integrations = append(s.Integrations, in)
		s.NotGranted = append(s.NotGranted, string(lane))
	}
	s.Names = map[string]string{}
	for i := range config.MaxConnections {
		name := fmt.Sprintf("%s_%03d", strings.Repeat("m", 36), i)
		in := Integration{Kind: name, Lane: name, On: true, Shared: true, Tool: string(seataccess.ToolBuiltin)}
		if i == 0 {
			in.Permissions, in.PermissionNames, in.Pending = permissions, names, pending
		}
		granted(&in)
		s.Integrations = append(s.Integrations, in)
		s.NotGranted = append(s.NotGranted, name)
		s.Names[name] = strings.Repeat("வ", 40) + " (" + name + ")"
	}
	for i := range 300 {
		ts := ToolServer{Server: fmt.Sprintf("%s-%03d", long("server", 200), i),
			Default: string(config.MCPToolApprove)}
		for j := range 300 {
			tool := fmt.Sprintf("%s-%03d", long("tool", 200), j)
			ts.Allow, ts.Approve, ts.Blocked = append(ts.Allow, tool+"a"), append(ts.Approve, tool+"b"),
				append(ts.Blocked, tool+"c")
		}
		s.MCP = append(s.MCP, ts)
	}
	for i := range 200 {
		text := fmt.Sprintf("%d %s %s", i, quoting, long("policy", 4000))
		s.Policies = append(s.Policies, Policy{Digest: digestOf([]byte(text)), Text: excerpt(text)})
		s.Setup = append(s.Setup, SetupStep{From: SetupFromSeat, Name: long(fmt.Sprintf("step-%03d", i), 300),
			Brief: digestOf([]byte(text))})
	}
	return s
}

// THE LARGEST SNAPSHOT FITS ITS RECORD. However much a company grants a seat,
// its snapshot encodes under MaxSnapshotBytes, which is under the access log's
// own bound on one, so a told record is never refused for its size; bounding
// is idempotent, and a change past every cap still moves the digest and is
// told.
//
// Mutation: drop the compaction levels from bound and the snapshot is
// megabytes; drop the folded digests and the change in the tail is lost.
func TestTheLargestSnapshotFitsItsRecord(t *testing.T) {
	t.Parallel()
	if MaxSnapshotBytes > accessdomain.SnapshotMaxBytes {
		t.Fatalf("a snapshot may encode to %d bytes and a told record holds %d", MaxSnapshotBytes,
			accessdomain.SnapshotMaxBytes)
	}
	big := bound(largestSnapshot(""))
	if n := len(big.JSON()); n > MaxSnapshotBytes {
		t.Fatalf("the largest snapshot encodes to %d bytes, past %d", n, MaxSnapshotBytes)
	}
	if again := bound(big); string(again.JSON()) != string(big.JSON()) {
		t.Error("bounding a bounded snapshot moves it")
	}
	moved := bound(largestSnapshot("-moved"))
	if moved.Digest() == big.Digest() {
		t.Fatal("a scope entry past every cap changed and the digest did not")
	}
	if changes := Diff(big, moved); len(changes) == 0 {
		t.Error("a scope entry past every cap changed and nothing is told")
	}
	if YourAccess(big, nil) == "" {
		t.Error("the largest snapshot renders no Your access section")
	}
}

// A SNAPSHOT SHORTENED TO FIT IS COMPARED AT ITS OWN LEVEL. A seat whose last
// told snapshot fit whole, and whose snapshot now has to be shortened, is not
// told the entries the shorter one leaves out as gone.
//
// Mutation: diff the two levels as they are and every entry past four is told
// as removed.
func TestAShortenedSnapshotIsComparedAtItsOwnLevel(t *testing.T) {
	t.Parallel()
	small := Snapshot{V: Version, Integrations: []Integration{{Kind: "hub", Lane: "hub", On: true,
		Scope: []string{"acme/a", "acme/b", "acme/c", "acme/d", "acme/e", "acme/f"}, Tool: "live"}}}
	whole := bound(small)
	short := whole.at(1)
	if whole.Compact != 0 || short.Compact != 1 || len(short.Integrations[0].Scope) != compactCap {
		t.Fatalf("the premise: levels %d and %d, %d entries shown", whole.Compact, short.Compact,
			len(short.Integrations[0].Scope))
	}
	if changes := Diff(whole, short); len(changes) != 0 {
		t.Errorf("one access at two levels is told as %+v", changes)
	}
}

// A HOST'S READ COMMANDS ARE BOUNDED: each list stops at its cap and counts
// the rest, every line is shortened, a host past the scope cap lists none,
// and the shorter levels drop them, so the snapshot keeps its size bound.
//
// Mutation: skip the per-host cap in at and the first host lists forty.
func TestAHostsReadCommandsAreBounded(t *testing.T) {
	t.Parallel()
	in := Integration{Kind: "ssh", Lane: "ssh", On: true}
	for i := range MaxScope + 2 {
		host := fmt.Sprintf("host-%02d", i)
		in.Scope = append(in.Scope, host)
		hc := HostCommands{Host: host}
		for j := range 40 {
			hc.Run = append(hc.Run, fmt.Sprintf("cmd-%02d %s", j, strings.Repeat("x", 400)))
		}
		in.Commands = append(in.Commands, hc)
	}
	whole := bound(Snapshot{V: Version, Integrations: []Integration{in}})
	if whole.Compact != 0 {
		t.Fatalf("the premise: level %d", whole.Compact)
	}
	got := whole.Integrations[0].Commands
	if len(got) != MaxScope {
		t.Fatalf("%d hosts list commands, want the %d in scope", len(got), MaxScope)
	}
	for _, hc := range got {
		if len(hc.Run) != MaxCommands || hc.More != 40-MaxCommands {
			t.Fatalf("host %s lists %d commands and %d more", hc.Host, len(hc.Run), hc.More)
		}
		for _, line := range hc.Run {
			if len(line) > ItemMaxBytes {
				t.Fatalf("a command line of %d bytes, past %d", len(line), ItemMaxBytes)
			}
		}
	}
	if n := len(whole.JSON()); n > MaxSnapshotBytes {
		t.Fatalf("the snapshot encodes to %d bytes, past %d", n, MaxSnapshotBytes)
	}
	if short := whole.at(1); short.Integrations[0].Commands != nil {
		t.Error("the shorter level keeps the read commands")
	}
}

// holding is a seat on one lane whose credential holds grants, at compaction level.
func holding(level int, grants ...seataccess.Grant) Snapshot {
	in := Integration{Kind: "robots", Lane: "robots", On: true, Level: "view", Tool: "live"}
	in.Grants, in.GrantsMore, in.GrantsDigest = grantLines(nil, grants)
	return bound(Snapshot{V: Version, Integrations: []Integration{in}}).at(level)
}

// grantsNamed is a grant of each permission from to to, by its number.
func grantsNamed(from, to int) []seataccess.Grant {
	var out []seataccess.Grant
	for i := from; i <= to; i++ {
		out = append(out, seataccess.Grant{Permission: fmt.Sprintf("logs.%02d", i)})
	}
	return out
}

// across is one grant on entries of its scope.
func across(entries ...string) seataccess.Grant {
	return seataccess.Grant{Permission: "logs.read", Scope: entries}
}

// GRANTS PAST THE FOLD ARE COUNTED, AND ONE THAT COMES OR GOES THERE IS TOLD AND MOVES
// THE DIGEST, whichever way it is folded: past the grants shown, or past the entries
// shown of one grant's scope. One that only moved past the fold is told as nothing.
//
// Mutation: leave the digest out of the comparison and what is folded changes in
// silence; name whatever left the shown ones and a grant that is held is told as gone.
func TestAGrantPastTheFoldIsTold(t *testing.T) {
	t.Parallel()
	zones := func(from, to int) []string {
		var out []string
		for i := from; i <= to; i++ {
			out = append(out, fmt.Sprintf("zone-%02d", i))
		}
		return out
	}
	const folded = "what your Crewlet grant adds beside your level changed, and some of that might be " +
		"missing here; you now hold %s there."
	some := func(n int) string { return fmt.Sprintf(folded, count(n, "permission")) }
	long := strings.Repeat("logs ", 60)
	for name, tc := range map[string]struct {
		level   int
		was, is []seataccess.Grant
		says    []string
		kind    ChangeKind
	}{
		"one more": {1, grantsNamed(1, 9), grantsNamed(1, 10), []string{some(10)}, ChangeGrantAdded},
		"one less": {1, grantsNamed(1, 10), grantsNamed(1, 9), []string{some(9)}, ChangeGrantRemoved},
		"one for another": {1, append(grantsNamed(1, 9), across("a")), append(grantsNamed(1, 9), across("b")),
			[]string{some(10)}, ChangeGrantAdded},
		"one more among the shown": {1, grantsNamed(1, 9), grantsNamed(0, 9), []string{
			"your Crewlet grant now adds logs.00 beside your level.", some(10)}, ChangeGrantAdded},
		"one less among the shown": {1, grantsNamed(0, 9), grantsNamed(1, 9), []string{
			"logs.00 is no longer in your Crewlet grant.", some(9)}, ChangeGrantRemoved},
		"one more, each counted alone": {2, grantsNamed(1, 1), grantsNamed(1, 2), []string{some(2)}, ChangeGrantAdded},
		"an entry of one grant's scope for another": {0, []seataccess.Grant{across(zones(1, 20)...)},
			[]seataccess.Grant{across(append(zones(1, 19), "zone-99")...)}, []string{some(1)}, ChangeGrantAdded},
		"one more that reads like another": {0, []seataccess.Grant{across(zones(1, 20)...)},
			[]seataccess.Grant{across(zones(1, 20)...), across(append(zones(1, 19), "zone-99")...)},
			[]string{some(2)}, ChangeGrantAdded},
		"a long name for another": {0, []seataccess.Grant{{Permission: long + "read"}},
			[]seataccess.Grant{{Permission: long + "write"}}, []string{
				"your Crewlet grant now adds " + seataccess.SaidID(shortened(long+"write")) + " beside your level.",
				seataccess.SaidID(shortened(long+"read")) + " is no longer in your Crewlet grant."}, ChangeGrantAdded},
		"the same grants": {1, grantsNamed(1, 9), grantsNamed(1, 9), nil, ""},
	} {
		was, is := holding(tc.level, tc.was...), holding(tc.level, tc.is...)
		var lines []string
		changes := Diff(was, is)
		for _, c := range changes {
			_, line, _ := strings.Cut(c.Line, ": ")
			lines = append(lines, line)
		}
		if got, want := strings.Join(lines, "\n"), strings.Join(tc.says, "\n"); got != want {
			t.Errorf("%s is told as\n%s\nwant\n%s", name, got, want)
		}
		if len(changes) > 0 && changes[0].Kind != tc.kind {
			t.Errorf("%s is told as %s, want %s", name, changes[0].Kind, tc.kind)
		}
		if moved := was.Digest() != is.Digest(); moved != (tc.says != nil) {
			t.Errorf("%s: the digest moved: %v", name, moved)
		}
	}
	if changes := Diff(holding(0, grantsNamed(1, 9)...), holding(1, grantsNamed(1, 9)...)); len(changes) != 0 {
		t.Errorf("one seat's grants at two levels are told as %+v", changes)
	}
}

// WHAT A FOLDED GRANT SAYS: the first by name and how many more, and a name that is
// shortened still ends where its quotes do.
//
// Mutation: shorten a grant's line in place of its name and the quote stays open.
func TestAFoldedGrantSaysHowManyMore(t *testing.T) {
	t.Parallel()
	var wide []string
	for i := range MaxScope + 3 {
		wide = append(wide, fmt.Sprintf("z%02d", i))
	}
	long := seataccess.Grant{Permission: "Read " + strings.Repeat("logs ", 60), Scope: []string{"acme-prod"}}
	for name, tc := range map[string]struct {
		s    Snapshot
		says string
	}{
		"many grants":       {holding(1, grantsNamed(1, 9)...), "Beside it: logs.01; logs.02; logs.03; logs.04; and 5 more. "},
		"none by name":      {holding(2, grantsNamed(1, 9)...), "Beside it: 9 more permissions. "},
		"a long scope":      {holding(0, across(wide...)), ", z14, z15, and 3 more. "},
		"a long permission": {holding(0, long), `" on acme-prod. `},
	} {
		if got := YourAccess(tc.s, nil); !strings.Contains(got, tc.says) {
			t.Errorf("%s: the brief says\n%s\nwant it to hold\n%s", name, got, tc.says)
		}
	}
	line := holding(0, long).Integrations[0].Grants[0]
	if grantNamed(line) != line || strings.Count(line, `"`) != 2 || len(line) > 2*ItemMaxBytes {
		t.Errorf("a long permission is said as %q", line)
	}
}

// WHEN A GRANT LAPSES IS NO CHANGE OF ACCESS, and neither are a module's own words for
// its grants: either moving leaves the digest, so a pending review stays as it was.
//
// Mutation: digest a grant's line whole, or keep the words, and this is red.
func TestWhenAGrantLapsesIsNoChange(t *testing.T) {
	t.Parallel()
	was := holding(0, grantsNamed(1, 2)...)
	is := holding(0, grantsNamed(1, 2)...)
	is.Integrations[0].Grants[0] += " until 2026-11-15 18:00 UTC, for one change to orders"
	is.Integrations[0].GrantTerms = &seataccess.GrantTerms{Refusal: "403"}
	if changes := Diff(was, is); len(changes) != 0 || was.Digest() != is.Digest() {
		t.Errorf("a grant's lapse is told as %+v and moves the digest: %v", changes, was.Digest() != is.Digest())
	}
}
