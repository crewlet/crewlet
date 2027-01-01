package coord_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/textcut"
)

// sixFold is n bytes JSON writes as six each.
func sixFold(n int) string { return strings.Repeat("\x01", n) }

// widestRecord is a node's status with every field at the most its writer
// keeps: every text far past its bound in plain bytes, which a cut keeps at
// exactly its bound as stored (an escaped one stores at most that), every
// list past its bound, every count and epoch at its largest, every instant to
// the nanosecond and a float at its longest.
func widestRecord(unlisted int) coord.NodeStatusRecord {
	long := strings.Repeat("a", 4096)
	seat := uuid.MustParse("6f1c2a3b-4d5e-5f60-8172-839405a6b7c8")
	cell := coord.RunnerCell{State: coord.RunnerState(long), Detail: long, Fix: long, CheckedAt: widestInstant}
	servers := make([]string, 4*coord.MaxInfraServers)
	for i := range servers {
		servers[i] = long
	}
	mcp := coord.MCPServerStatus{Server: "jira", Shared: true, Started: math.MaxInt, Failed: math.MaxInt,
		Waiting: math.MaxInt, Tools: math.MaxInt, Error: long, ErrorSeat: seat, ErrorClass: long,
		DownSince: widestInstant, Restarts: math.MaxInt, Wait: long, WaitSeat: seat, WaitingSince: widestInstant,
		RefusedCount: math.MaxInt, ShadowedCount: math.MaxInt}
	for i := range 4 * coord.MaxMCPToolNotes {
		mcp.Refused = append(mcp.Refused, coord.MCPToolRefusal{Tool: long, Reason: long + fmt.Sprint(i)})
		mcp.Shadowed = append(mcp.Shadowed, coord.MCPToolShadow{Tool: long, By: long + fmt.Sprint(i)})
	}
	for i := range unlisted {
		mcp.Unlisted = append(mcp.Unlisted, fmt.Sprintf("%s%06d", sixFold(coord.MaxMCPToolNameBytes-6), i))
	}
	used := -1.2345678901234567e-06
	model := coord.ModelStatus{Key: "default", Plan: long, SignIn: long, Resolves: true,
		SittingOut: &coord.ModelSitOut{Until: widestInstant, ResetsAt: widestInstant, Since: widestInstant,
			Left: math.MinInt64, Window: long, Of: long, Said: long},
		LastAnswer: widestInstant, AnsweredAgo: math.MinInt64,
		LastFailure: &coord.ModelFailure{Kind: long, At: widestInstant, Ago: math.MinInt64, Said: long},
		ParkedCount: math.MaxInt, ParkedSince: widestInstant, ParkedFor: math.MinInt64,
		HomesCount: math.MaxInt, RunningCount: math.MaxInt,
		HostLogin: &coord.HostLogin{State: coord.HostLoginState(long), Method: long, Account: long, Detail: long,
			CheckedAt: widestInstant}}
	for range 4 * coord.MaxModelParkedSeats {
		model.Parked = append(model.Parked, coord.ParkedSeat{Seat: seat, Since: widestInstant})
	}
	name := func(i int) string { return fmt.Sprintf("%0*d", coord.MaxFleetHomeNameBytes, i) }
	for i := range widestFleetWork {
		model.Homes = append(model.Homes, coord.FleetHome{Fleet: name(i), Subject: name(i), Job: name(i),
			At: widestInstant, Ago: math.MinInt64})
	}
	for i := range widestFleetWork {
		model.Running = append(model.Running, coord.FleetRunning{Fleet: name(i), Subject: name(i), Job: name(i),
			Since: widestInstant, Ago: math.MinInt64})
	}
	resetsIn := time.Duration(math.MaxInt64)
	for range 4 * coord.MaxModelLimits {
		model.Limits = append(model.Limits, coord.ModelLimit{Window: long, Hours: math.MaxInt, Model: long,
			State: long, Used: &used, ResetsAt: widestInstant, Seen: widestInstant, SeenAgo: math.MinInt64,
			ResetsIn: &resetsIn, Read: true})
	}
	reads := &coord.HarnessReads{Version: math.MaxInt}
	for i := range widestHarnessKeys {
		reads.Keys = append(reads.Keys, fmt.Sprintf("%0*d", secrets.MaxStreamKeyIDBytes, i))
	}
	widest := -1.2345678901234567e-300
	reading := &machine.Reading{At: widestInstant, CPU: &machine.CPU{Cores: widest, Limited: true, Used: &widest,
		IOWait: &widest, Steal: &widest, LoadAverage: &[3]float64{widest, widest, widest}},
		Memory: &machine.Memory{Total: math.MinInt64, Used: math.MinInt64, Available: math.MinInt64,
			SwapTotal: new(int64(math.MinInt64)), SwapUsed: new(int64(math.MinInt64))},
		Network:  &machine.Network{In: math.MinInt64, Out: math.MinInt64},
		Pressure: &machine.Pressure{CPU: &widest, Memory: &widest, IO: &widest},
		System:   machine.System{OS: long, Kernel: long, Arch: "loong64", BootedAt: widestInstant}}
	for range 4 * coord.MaxMachineVolumes {
		reading.Volumes = append(reading.Volumes, machine.Volume{Mount: long, Holds: machine.Holdings,
			Total: math.MinInt64, Used: math.MinInt64, Free: math.MinInt64, Read: new(int64(math.MinInt64)),
			Written: new(int64(math.MinInt64))})
	}
	share := machine.Share{Cores: &widest, Memory: new(int64(math.MinInt64))}
	all := &machine.Together{Count: math.MinInt, Share: share}
	reading.Crewlet = &machine.Crewlet{Engine: share, Runs: all, Checks: all}
	for range 4 * coord.MaxMachineBoxes {
		reading.Crewlet.Boxes = append(reading.Crewlet.Boxes, machine.Box{ID: long, Agent: long, TurnID: long,
			Check: long, Share: share})
	}
	taken := &coord.QuotaTaken{Used: widest, Hard: widest}
	var errs []coord.NodeError
	for range 4 * coord.MaxNodeErrors {
		errs = append(errs, coord.NodeError{Name: long, Component: long, Lines: math.MaxInt, Since: widestInstant,
			Last: widestInstant, Said: long})
	}
	alarms := &coord.AlarmRuns{More: math.MaxInt - 3*coord.MaxAlarmRuns}
	for range 4 * coord.MaxAlarmRuns {
		alarms.Runs = append(alarms.Runs, coord.AlarmRun{Kind: long, Entry: long, Since: widestInstant, Stands: true,
			Settled: true})
	}
	mail := &coord.MailStatus{Carries: math.MinInt, State: coord.MailState(long), Since: widestInstant, Works: true, Sends: true, Address: long}
	for range 4 * coord.MaxMailTests {
		mail.Tests = append(mail.Tests, coord.MailTest{Name: long, Answer: coord.MailAnswer(long), Said: long, Asked: widestInstant})
	}
	files := &coord.FilesStatus{Version: math.MaxUint64, Puts: math.MinInt, Signed: fleettime.StoredDeadline(widestInstant)}
	for range 4 * coord.MaxObjectBackends {
		files.Unopened = append(files.Unopened, coord.UnopenedStore{At: math.MinInt, Why: long})
	}
	endings := &coord.EndingsStuck{Runs: math.MaxInt, Seat: long, Since: widestInstant, Error: long}
	for range 4 * coord.MaxEndingsStuck {
		endings.HoldInbox = append(endings.HoldInbox, uuid.NewString())
		endings.Others = append(endings.Others, uuid.NewString())
	}
	const key = "0123456789ab"
	keys := &coord.KeysStatus{Newest: key, Store: key, Use: math.MaxInt, Shut: []string{long, key, key, key}}
	return coord.NodeStatusRecord{Node: "node-9", Epoch: math.MaxInt64, At: widestInstant,
		MCP: []coord.MCPServerStatus{mcp}, Models: []coord.ModelStatus{model},
		Runners: &coord.RunnerStatus{Direct: cell, Container: cell},
		Infra: coord.NodeInfra{Address: long, Cluster: long, BrokerServers: servers, ObjectsBackend: long,
			Bucket: long, Region: long, Endpoint: long, RestsOnCopies: math.MaxInt},
		ResumesBlocked: &coord.ResumesBlocked{Runs: math.MaxInt, Seat: long, Kind: long, Since: widestInstant},
		Clock:          &coord.RefusedClock{Connection: long, Ahead: math.MinInt64, Since: widestInstant},
		Endings:        endings,
		Machine:        reading,
		Errors:         errs,
		Alarms:         alarms,
		Mail:           mail,
		Files:          files,
		Keys:           keys,
		HarnessReads:   reads,
		Backups: &coord.BackupSchedule{Dir: long, Interval: math.MaxInt64, Kept: math.MaxInt, Bytes: math.MaxInt64,
			Newest: widestInstant, Next: widestInstant, Taking: widestInstant, Owed: long,
			Since: widestInstant, Needs: math.MaxInt64, Free: math.MaxInt64,
			Tests: coord.BackupTests{Passed: widestInstant, Refused: widestInstant, InARow: math.MaxInt,
				Since: widestInstant, Owed: long, Needs: math.MaxInt64, Free: math.MaxInt64, Unproven: true},
			Copies: &coord.BackupCopies{Where: long, Kept: math.MaxInt, Newest: widestInstant, Copying: widestInstant,
				Since: widestInstant, Failure: long, Overdue: true}},
		BoxPods: &coord.BoxPods{At: widestInstant, Runs: math.MinInt, Checks: math.MinInt, Questions: math.MinInt, Measured: math.MinInt,
			Cores: &widest, Memory: new(int64(math.MinInt64)), Quota: &coord.BoxQuota{Pods: taken, RequestsCores: taken,
				RequestsMemory: taken, LimitsCores: taken, LimitsMemory: taken}},
	}
}

// widestHarnessKeys is how many of the longest key ids a node's own row says.
const widestHarnessKeys = coord.MaxHarnessReadsKeyBytes / (secrets.MaxStreamKeyIDBytes + len(`"",`))

// EVERY ROW CLASS'S WIDEST RECORD FITS ITS BOUND, as the store encodes it: a node's
// own row with every runner cell, infra text and server at what its writer keeps, an
// MCP row with every count, text and note at its most, a model row likewise, a machine row of every volume holding every thing and every
// box it may name, a row of the boxes on Kubernetes under every bound a quota has, an
// error row of every name it may hold and an alarm row of every run. Each text is at
// exactly its bound AS STORED, so the whole row is held to the sum, under
// coord.MaxNodeStatusRowBytes; an MCP row past it only by its unlisted keys, which are
// cut by count.
//
// Mutation: raise MaxMCPErrorBytes to sixteen kibibytes, and the MCP row is
// refused.
func TestEveryNodeStatusRowsWidestRecordFitsItsBound(t *testing.T) {
	t.Parallel()
	rows, err := widestRecord(0).Rows()
	if err != nil {
		t.Fatalf("the widest record's rows: %v", err)
	}
	seen := map[coord.NodeStatusClass]int{}
	for _, row := range rows {
		seen[row.Key.Class] = len(row.Value)
		if len(row.Value) > coord.MaxNodeStatusRowBytes {
			t.Errorf("the widest %s row is stored as %d bytes, past its class's %d", row.Key.Class,
				len(row.Value), coord.MaxNodeStatusRowBytes)
		}
	}
	if reads := coord.AssembleNodeStatusRecords(rows)[0].HarnessReads; reads == nil ||
		len(reads.Keys) != widestHarnessKeys {
		t.Errorf("premise: the widest own row says %+v, want all %d of its keys", reads, widestHarnessKeys)
	}
	if len(seen) != len(coord.NodeStatusClasses) {
		t.Fatalf("premise: the widest record wrote rows of %v, want every class", seen)
	}
	// THE PREMISE: each text is at its bound as stored, never cut shorter.
	read := coord.AssembleNodeStatusRecords(rows)[0]
	for what, got := range map[string][2]int{
		"an MCP error":        {len(read.MCP[0].Error), coord.MaxMCPErrorBytes},
		"a sit-out's words":   {len(read.Models[0].SittingOut.Said), coord.MaxModelSaidBytes},
		"a refused clock":     {len(read.Clock.Connection), coord.MaxClockConnectionBytes},
		"an infra address":    {len(read.Infra.Address), coord.MaxInfraText},
		"a runner cell's fix": {len(read.Runners.Container.Fix), coord.MaxModelSaidBytes},
		"a volume's mount":    {len(read.Machine.Volumes[0].Mount), coord.MaxMachineNameBytes},
		"a box's agent":       {len(read.Machine.Crewlet.Boxes[0].Agent), coord.MaxMachineBoxNameBytes},
		"a box's turn":        {len(read.Machine.Crewlet.Boxes[0].TurnID), coord.MaxMachineBoxIDBytes},
		"a backup directory":  {len(read.Backups.Dir), coord.MaxBackupDirBytes},
		"a copy's bucket":     {len(read.Backups.Copies.Where), coord.MaxBackupWhereBytes},
		"a copy's failure":    {len(read.Backups.Copies.Failure), coord.MaxBackupCopyFailureBytes},
		"an error's name":     {len(read.Errors[0].Name), coord.MaxErrorNameBytes},
		"an error's words":    {len(read.Errors[0].Said), coord.MaxErrorSaidBytes},
		"an alarm's kind":     {len(read.Alarms.Runs[0].Kind), coord.MaxAlarmNameBytes},
		"an alarm's entry":    {len(read.Alarms.Runs[0].Entry), coord.MaxAlarmNameBytes},
		"the alarms left out": {read.Alarms.More, math.MaxInt},
		"a mail test's name":  {len(read.Mail.Tests[0].Name), coord.MaxMailWordBytes},
		"a mail test's words": {len(read.Mail.Tests[0].Said), coord.MaxMailSaidBytes},
		"a mail address":      {len(read.Mail.Address), coord.MaxMailAddressBytes},
		"an unopened store":   {len(read.Files.Unopened[0].Why), coord.MaxUnopenedWhyBytes},
		"the unopened stores": {len(read.Files.Unopened), coord.MaxObjectBackends},
		"the shut keys":       {len(read.Keys.Shut), 2},
		"the stuck endings":   {len(read.Endings.HoldInbox) + len(read.Endings.Others), coord.MaxEndingsStuck},
		"a stuck run's seat":  {len(read.Endings.Seat), iam.MaxLogin},
		"an ending's error":   {len(read.Endings.Error), coord.MaxEndingErrorBytes},
	} {
		if got[0] != got[1] {
			t.Errorf("premise: %s is stored as %d bytes, want its bound %d", what, got[0], got[1])
		}
	}
	t.Logf("the widest rows are stored as %v bytes", seen)
}

// AN MCP ROW'S UNLISTED KEYS ARE KEPT WHOLE, the first by sort, as many as its
// row holds beside its widest other parts, and counted where not all are: a
// key cut short would name a tool nobody wrote. A list that fits travels whole
// and uncounted, and the reader reads the count back.
//
// Mutation: drop the count, and the cut list reads as whole.
func TestAnMCPRowsUnlistedKeysAreKeptWholeAndCountedPastTheRow(t *testing.T) {
	t.Parallel()
	r := widestRecord(1000)
	rows, err := r.Rows()
	if err != nil {
		t.Fatalf("a record of 1,000 unlisted keys is refused: %v", err)
	}
	got := coord.AssembleNodeStatusRecords(rows)[0].MCP[0]
	want := r.MCP[0].Unlisted
	if len(got.Unlisted) == 0 || len(got.Unlisted) == len(want) || got.UnlistedCount != len(want) ||
		!slices.Equal(got.Unlisted, want[:len(got.Unlisted)]) {
		t.Errorf("1,000 unlisted keys read back as %d of them, counted %d, want the first whole and 1,000",
			len(got.Unlisted), got.UnlistedCount)
	}
	if got.Error == "" || got.Wait == "" || len(got.Refused) != coord.MaxMCPToolNotes ||
		len(got.Shadowed) != coord.MaxMCPToolNotes {
		t.Errorf("the keys crowded out the row's other parts: %+v", got)
	}
	for _, row := range rows {
		if row.Key.Class == coord.NodeStatusMCP && len(row.Value) > coord.MaxNodeStatusRowBytes {
			t.Errorf("the MCP row is stored as %d bytes, past %d", len(row.Value), coord.MaxNodeStatusRowBytes)
		}
	}

	few := coord.NodeStatusRecord{Node: "n1", Epoch: 1, MCP: []coord.MCPServerStatus{{Server: "jira",
		Unlisted: []string{"jira_add_coment", "jira_close"}}}}
	if got := recorded(t, few).MCP[0]; !slices.Equal(got.Unlisted, few.MCP[0].Unlisted) || got.UnlistedCount != 0 {
		t.Errorf("two unlisted keys read back as %v counted %d, want both, uncounted", got.Unlisted,
			got.UnlistedCount)
	}
}

// widestFleetWork is how many homes and calls in flight the widest record's
// model row carries: past what any row holds at their widest names.
const widestFleetWork = 256

// A MODEL ROW'S FLEET WORK IS KEPT AS FAR AS ITS ROW HOLDS, AND COUNTED WHOLE:
// an entry with its widest work in flight and homes beside the row's widest
// other parts names its work in flight first, in order, then its homes, as
// many of each as the row holds, and each list's whole count where it names
// fewer, the writer's own where it is the larger, so a reader knows by how
// much it under-reports. Lists that fit travel whole and uncounted.
//
// Mutation: keep every entry in fitFleetWork whatever the row holds, and the
// widest record's model row is refused as past its class; count what the
// lists name rather than what the writer had, and the counts are wrong.
func TestAModelRowsFleetWorkIsKeptAsFarAsItsRowHoldsAndCounted(t *testing.T) {
	t.Parallel()
	r := widestRecord(0)
	rows, err := r.Rows()
	if err != nil {
		t.Fatalf("the widest record's rows: %v", err)
	}
	got, want := coord.AssembleNodeStatusRecords(rows)[0].Models[0], r.Models[0]
	if len(got.Running) == 0 || got.RunningCount != math.MaxInt || got.Running[0].Subject != want.Running[0].Subject ||
		got.HomesCount != math.MaxInt || len(got.Homes) >= widestFleetWork {
		t.Errorf("the widest model row names %d running of %d counted, %d homes of %d counted, want the "+
			"opening of each that fits and every list's whole count", len(got.Running), got.RunningCount,
			len(got.Homes), got.HomesCount)
	}
	if len(got.Limits) != coord.MaxModelLimits || got.SittingOut == nil || got.HostLogin == nil {
		t.Errorf("the fleet work crowded out the row's other parts: %+v", got)
	}

	// SHORT NAMES PAST WHAT THE ROW HOLDS: cut by bytes, counted by what the
	// writer had.
	many := coord.ModelStatus{Key: "default"}
	for i := range 1000 {
		many.Running = append(many.Running, coord.FleetRunning{Fleet: "opus", Subject: fmt.Sprint(i),
			Job: "execute", Since: widestInstant})
		many.Homes = append(many.Homes, coord.FleetHome{Fleet: "opus", Subject: fmt.Sprint(i), Job: "execute",
			At: widestInstant})
	}
	read := recorded(t, coord.NodeStatusRecord{Node: "n1", Epoch: 1, Models: []coord.ModelStatus{many}}).Models[0]
	if len(read.Running) == 0 || len(read.Running) >= 1000 || read.RunningCount != 1000 || read.HomesCount != 1000 {
		t.Errorf("a thousand short calls and homes read back as %d running counted %d and %d homes counted %d, "+
			"want the opening of each counted a thousand", len(read.Running), read.RunningCount, len(read.Homes),
			read.HomesCount)
	}

	few := coord.NodeStatusRecord{Node: "n1", Epoch: 1, Models: []coord.ModelStatus{{Key: "default",
		Running: []coord.FleetRunning{{Fleet: "opus", Subject: "sre", Job: "execute", Since: widestInstant}},
		Homes:   []coord.FleetHome{{Fleet: "opus", Subject: "sre", Job: "execute", At: widestInstant}}}}}
	if got := recorded(t, few).Models[0]; len(got.Running) != 1 || len(got.Homes) != 1 ||
		got.RunningCount != 0 || got.HomesCount != 0 {
		t.Errorf("one running and one home read back as %d and %d, counted %d and %d, want both whole, "+
			"uncounted", len(got.Running), len(got.Homes), got.RunningCount, got.HomesCount)
	}
	few.Models[0].RunningCount, few.Models[0].HomesCount = 300, 40
	if got := recorded(t, few).Models[0]; len(got.Running) != 1 || got.RunningCount != 300 || got.HomesCount != 40 {
		t.Errorf("a writer counting 300 running and 40 homes read back as %d running counted %d, homes "+
			"counted %d, want its own counts", len(got.Running), got.RunningCount, got.HomesCount)
	}
}

// EVERY MODEL ROW HOLDS ITS FLEET WORK AND ITS COUNTS WITHIN ITS BOUND, at
// every name's width, count and epoch: work in flight that fills the row
// still leaves the homes the count they keep where none of them fit, so the
// row is within coord.MaxNodeStatusRowBytes at the widest epoch, and it holds
// as much of each list as fits, work in flight first: one more entry of a cut
// list would pass the bound beside the least the lists after it take, their
// count. Each list is counted exactly where it is cut.
//
// Mutation: fit the work in flight before the homes' count is in the row, and
// rows pass the bound; reserve the homes' empty list too, or keep the work in
// flight's count while fitting it whole, and a row holds an entry fewer.
func TestEveryModelRowHoldsItsFleetWorkAndCountsWithinItsBound(t *testing.T) {
	t.Parallel()
	const calls = 256 // past what a row holds at any width: 16 KiB is 186 of the shortest
	since := widestInstant.Format(time.RFC3339Nano)
	for width := 1; width <= coord.MaxFleetHomeNameBytes; width++ {
		var running []coord.FleetRunning
		var homes []coord.FleetHome
		var wireRunning, wireHomes []map[string]any
		for i := range calls {
			name := fmt.Sprintf("%0*d", width, i)
			running = append(running, coord.FleetRunning{Fleet: "opus", Subject: name, Job: "execute",
				Since: widestInstant})
			homes = append(homes, coord.FleetHome{Fleet: "opus", Subject: name, Job: "execute", At: widestInstant})
			wireRunning = append(wireRunning, map[string]any{"fleet": "opus", "subject": name, "job": "execute",
				"since": since, "since_ago": json.Number("0")})
			wireHomes = append(wireHomes, map[string]any{"fleet": "opus", "subject": name, "job": "execute",
				"at": since, "home_ago": json.Number("0")})
		}
		// Strides of five and four meet every homes case at every epoch.
		h := []struct{ named, count int }{{0, 0}, {3, 0}, {3, 10}, {3, 5000}, {3, math.MaxInt}}[width%5]
		epoch := []int64{1, 42, 1_000_000, math.MaxInt64}[width%4]
		// Calls that fill the row, then as many as it held and one more:
		// where the list just fits whole, uncounted.
		for n := calls; ; {
			m := coord.ModelStatus{Key: "default", Running: running[:n], Homes: homes[:h.named], HomesCount: h.count}
			what := fmt.Sprintf("%d running of width %d beside %d homes counted %d, epoch %d", n, width, h.named,
				h.count, epoch)
			kept := fleetWorkFits(t, what, coord.NodeStatusRecord{Node: "n1", Epoch: epoch,
				Models: []coord.ModelStatus{m}}, []fleetWorkList{{"running", wireRunning[:n], n},
				{"homes", wireHomes[:h.named], max(h.count, h.named)}})
			if n != calls || kept >= n {
				break
			}
			n = kept + 1
		}
	}
}

// fleetWorkList is one fleet work list as a model row names it whole, and the
// count its writer had.
type fleetWorkList struct {
	key   string
	wire  []map[string]any
	whole int
}

// fleetWorkFits holds r's one model row within its bound at the widest
// epoch, its lists a prefix of what the writer had, counted where cut, and
// each cut list as long as the row holds beside the counts of the lists after
// it; it is how many entries the first list kept.
func fleetWorkFits(t *testing.T, what string, r coord.NodeStatusRecord, lists []fleetWorkList) int {
	t.Helper()
	rows, err := r.Rows()
	if err != nil {
		t.Errorf("%s: the rows are refused: %v", what, err)
		return 0
	}
	i := slices.IndexFunc(rows, func(row coord.NodeStatusRow) bool { return row.Key.Class == coord.NodeStatusModel })
	dec := json.NewDecoder(bytes.NewReader(rows[i].Value))
	dec.UseNumber()
	var row map[string]any
	if err := dec.Decode(&row); err != nil {
		t.Fatalf("%s: the model row %s does not decode: %v", what, rows[i].Value, err)
	}
	row["epoch"] = json.Number(fmt.Sprint(int64(math.MaxInt64)))
	size := func(row map[string]any) int {
		raw, _ := json.Marshal(row)
		return len(raw)
	}
	if got := size(row); got > coord.MaxNodeStatusRowBytes {
		t.Errorf("%s: the model row at the widest epoch is %d bytes, past %d", what, got, coord.MaxNodeStatusRowBytes)
	}
	first := 0
	for at, list := range lists {
		kept, _ := row[list.key].([]any)
		for j, entry := range kept {
			if j >= len(list.wire) || !reflect.DeepEqual(entry, any(list.wire[j])) {
				t.Fatalf("%s: premise: %s entry %d is %v, want %v", what, list.key, j, entry, list.wire[j])
			}
		}
		if at == 0 {
			first = len(kept)
		}
		count, counted := row[list.key+"_count"]
		if want := fmt.Sprint(list.whole); counted != (len(kept) < list.whole) || counted && fmt.Sprint(count) != want {
			t.Errorf("%s: %d of %s kept counted %v, want %s counted only where cut", what, len(kept), list.key,
				count, want)
		}
		if len(kept) == len(list.wire) {
			continue
		}
		more := maps.Clone(row)
		more[list.key] = append(slices.Clone(kept), any(list.wire[len(kept)]))
		if len(kept)+1 == list.whole {
			delete(more, list.key+"_count")
		}
		for _, later := range lists[at+1:] {
			if delete(more, later.key); later.whole > 0 {
				more[later.key+"_count"] = later.whole
			}
		}
		if got := size(more); got <= coord.MaxNodeStatusRowBytes {
			t.Errorf("%s: the row keeps %d of %s where %d fit (%d bytes)", what, len(kept), list.key,
				len(kept)+1, got)
		}
	}
	return first
}

// A TEXT IS HELD TO ITS BOUND AS STORED, and keeps the longest cut that fits
// it: a text in bytes JSON writes as six (a control character, `<`), or a mix
// of them and plain and multibyte text, is cut to the longest marked prefix,
// whole runes, whose stored form is within the bound, which a search of every
// budget confirms; one within it travels as it was, whatever its own bytes.
//
// Mutation: measure the cut in its own bytes, and a six-fold sentence is
// stored at six times its bound; scale the budget down once instead of
// bisecting, and the cut is two escapes short.
func TestARowsTextIsHeldToItsBoundAsStored(t *testing.T) {
	t.Parallel()
	longest := func(s string, bound int) string {
		best := ""
		for budget := range bound + 1 {
			if c := textcut.Within(s, budget); len(c) > len(best) && jsonBytes(c) <= bound {
				best = c
			}
		}
		return best
	}
	for name, text := range map[string]string{
		"six-fold": sixFold(4 * coord.MaxMCPErrorBytes),
		"html":     strings.Repeat("<a&b>", coord.MaxMCPErrorBytes),
		"mixed":    strings.Repeat("é\x01\"\u2028", coord.MaxMCPErrorBytes),
		"plain":    strings.Repeat("a", 4*coord.MaxMCPErrorBytes),
	} {
		r := coord.NodeStatusRecord{Node: "n1", Epoch: 1, MCP: []coord.MCPServerStatus{{Server: "jira", Error: text}}}
		got := recorded(t, r).MCP[0].Error
		if want := longest(text, coord.MaxMCPErrorBytes); got != want || !strings.HasSuffix(got, "…") {
			t.Errorf("a %s error is stored as %d bytes (%d of its own), want the longest cut that fits %d: %d",
				name, jsonBytes(got), len(got), coord.MaxMCPErrorBytes, jsonBytes(want))
		}
	}
	within := strings.Repeat("é", coord.MaxMCPErrorBytes/2)
	r := coord.NodeStatusRecord{Node: "n1", Epoch: 1, MCP: []coord.MCPServerStatus{{Server: "wiki", Error: within}}}
	if got := recorded(t, r).MCP[0].Error; got != within {
		t.Errorf("an error within its bound as stored was cut to %q", got)
	}
}

// jsonBytes is how many bytes JSON writes s in, its quotes aside.
func jsonBytes(s string) int {
	raw, _ := json.Marshal(s)
	return len(raw) - 2
}

// A ROW'S KEY NAMES ITS CLASS, ITS NODE AND ITS NAME, escaped, and reads back
// as written; a key of another shape, a class nobody writes, a named class
// without its name or an own row with one is no row. A node id carrying a dot
// is one segment, so one node's filter never matches another's rows.
//
// Mutation: join the name to the node in one segment of a named class's
// key, and the keys do not read back.
func TestANodeStatusRowsKeyRoundTripsAndRefusesEveryOtherShape(t *testing.T) {
	t.Parallel()
	for _, k := range []coord.NodeStatusRowKey{
		{Class: coord.NodeStatusOwn, Node: "n1"},
		{Class: coord.NodeStatusMachine, Node: "pod.example.com"},
		{Class: coord.NodeStatusBoxPods, Node: "pod.example.com"},
		{Class: coord.NodeStatusErrors, Node: "pod.example.com"},
		{Class: coord.NodeStatusAlarms, Node: "pod.example.com"},
		{Class: coord.NodeStatusMail, Node: "pod.example.com"},
		{Class: coord.NodeStatusFiles, Node: "pod.example.com"},
		{Class: coord.NodeStatusRefusedClock, Node: "pod.example.com"},
		{Class: coord.NodeStatusEndings, Node: "pod.example.com"},
		{Class: coord.NodeStatusMCP, Node: "n1", Name: "jira.cloud"},
		{Class: coord.NodeStatusMCP, Node: "n1", Name: coord.ConnectionServer("desk", "search")},
		{Class: coord.NodeStatusModel, Node: "n1.x", Name: "gpt-5.1"},
	} {
		got, ok := coord.ParseNodeStatusKey(k.Key())
		if !ok || got != k {
			t.Errorf("%+v filed as %q read back as %+v (%t)", k, k.Key(), got, ok)
		}
	}
	for _, key := range []string{"n1", "node_status.n1.x", "mcp_status.n1", "seat_status.n1",
		"model_status.n1.a.b", coord.DocumentKey("node_status", "")} {
		if got, ok := coord.ParseNodeStatusKey(key); ok {
			t.Errorf("the key %q read as a row %+v", key, got)
		}
	}
	if (coord.NodeStatusRowKey{Class: coord.NodeStatusMCP, Node: "n1.x", Name: "a"}).Key() ==
		(coord.NodeStatusRowKey{Class: coord.NodeStatusMCP, Node: "n1", Name: "x"}).Key() {
		t.Error("two nodes' rows share a key")
	}
}

// A NODE IS COUNTED WHOLE OR NOT AT ALL from a listing's pass: a node any of
// whose rows is at a later epoch than its own (its writer began its next
// epoch, and the pass met it part-way) is not counted, never counted with part
// of its rows; a node whose rows are all at its own epoch is counted whole.
//
// Mutation: join a later-epoch row's node at its own epoch, and a partial
// node is counted.
func TestANodeWithARowAtALaterEpochIsNotCountedInPart(t *testing.T) {
	t.Parallel()
	rowsOf := func(r coord.NodeStatusRecord) []coord.NodeStatusRow {
		t.Helper()
		rows, err := r.Rows()
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	two := func(epoch int64) coord.NodeStatusRecord {
		return coord.NodeStatusRecord{Node: "n1", Epoch: epoch, MCP: []coord.MCPServerStatus{
			{Server: "a", Started: 1}, {Server: "b", Failed: 1}}}
	}
	at5, at6 := rowsOf(two(5)), rowsOf(two(6))
	// a is rewritten at 6 before the pass; b and the own row are not yet.
	moving := append([]coord.NodeStatusRow{at6[0]}, at5[1:]...)
	for name, c := range map[string]struct {
		rows    []coord.NodeStatusRow
		counted bool
	}{
		"a row at a later epoch than its own": {moving, false},
		"every row at its own epoch":          {at5, true},
	} {
		got := coord.AssembleNodeStatusRecords(c.rows)
		if counted := len(got) == 1; counted != c.counted || (counted && len(got[0].MCP) != 2) {
			t.Errorf("%s: assembled %+v, want counted %t and whole", name, got, c.counted)
		}
	}
}
