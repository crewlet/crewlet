package gather_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/gather"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/ssh"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// Each record source is the engine's own read as it stands.
var (
	_ gather.IntegrationStates = (*integration.CoordStore)(nil)
	_ gather.SeatAccess        = (*seataccess.CoordLedger)(nil)
	_ gather.SignIns           = (*kv.FleetStore)(nil)
	_ gather.ServerTests       = (*kv.FleetStore)(nil)
	_ gather.Nodes             = (*kv.Store)(nil)
	_ gather.NodeStatuses      = (*kv.FleetStore)(nil)
	_ gather.AccessLog         = (*accessdomain.Reader)(nil)
	_ gather.Usage             = usage.Reader{}
)

type fakeIntegrations []integration.State

func (f fakeIntegrations) LoadIntegrations(context.Context) ([]integration.State, error) {
	return f, nil
}

type fakeLedger map[integration.Kind]map[string]seataccess.Record

func (f fakeLedger) AllRecords(context.Context) (map[integration.Kind]map[string]seataccess.Record, error) {
	return f, nil
}

type fakeTools struct {
	listings []coord.MCPListing
	grants   []coord.OAuthGrant
}

func (f fakeTools) MCPListings(context.Context) ([]coord.MCPListing, error) {
	return f.listings, nil
}
func (f fakeTools) ListOAuthGrants(context.Context, coord.GrantFamily) ([]coord.OAuthGrant, error) {
	return f.grants, nil
}

// fakeNodes is live nodes n0, n1, … at presence epoch 1, each with the status
// record given at that epoch.
type fakeNodes []coord.NodeStatusRecord

// ListLive answers each node's presence lease.
func (f fakeNodes) ListLive(context.Context, coord.Class) ([]coord.Lease, error) {
	out := make([]coord.Lease, 0, len(f))
	for i := range f {
		out = append(out, coord.Lease{Resource: coord.NodeResource(fmt.Sprintf("n%d", i)), Epoch: 1})
	}
	return out, nil
}

// NodeStatusRecords answers each node's record through the bytes a store keeps
// its rows as, with the classes read names.
func (f fakeNodes) NodeStatusRecords(_ context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord,
	error) {
	var rows []coord.NodeStatusRow
	for i, r := range f {
		r.Node, r.Epoch = fmt.Sprintf("n%d", i), 1
		written, err := r.Rows()
		if err != nil {
			return nil, err
		}
		for _, row := range written {
			if slices.Contains(read.Classes(), row.Key.Class) {
				rows = append(rows, row)
			}
		}
	}
	return coord.AssembleNodeStatusRecords(rows), nil
}

type fakeTests []coord.SSHTest

func (f fakeTests) ListSSHTests(context.Context) ([]coord.SSHTest, error) { return f, nil }

type fakeAccess struct {
	use []accessdomain.HostUse
	err error
}

func (f fakeAccess) HostUse(context.Context, time.Time, time.Time, statelog.Freshness) ([]accessdomain.HostUse, error) {
	return f.use, f.err
}

type fakeAlarms []statelog.Alarm

func (f fakeAlarms) LatestAlarms() []statelog.Alarm { return f }
func (f fakeAlarms) AlarmsEvaluated() bool          { return true }

type fakeUsage struct {
	spend []usage.SpendRow
	calls map[string][]usage.ServerToolCallsRow
	err   error
}

func (f fakeUsage) Spend(context.Context, usage.SpendQuery) ([]usage.SpendRow, error) {
	return f.spend, f.err
}

// ServerToolCalls answers each server asked, in turn, as the estate's one
// read does.
func (f fakeUsage) ServerToolCalls(_ context.Context, q usage.ServerToolCallsQuery) ([]usage.ServerToolCallsRow, error) {
	var out []usage.ServerToolCallsRow
	for _, server := range q.Servers {
		for _, row := range f.calls[server] {
			row.Server = server
			out = append(out, row)
		}
	}
	return out, f.err
}

// awsConnection is a stack output for the slug acme in us-east-2.
const awsConnection = "arn:aws:rolesanywhere:us-east-2:111111111111:trust-anchor/0f0e0d0c-0b0a-4908-8706-050403020100," +
	"arn:aws:rolesanywhere:us-east-2:111111111111:profile/00010203-0405-4607-8809-0a0b0c0d0e0f," +
	"arn:aws:iam::111111111111:role/crewlet/acme/crewlet-acme-provisioner," +
	"arn:aws:rolesanywhere:us-east-2:111111111111:profile/10010203-0405-4607-8809-0a0b0c0d0e0f," +
	"arn:aws:iam::111111111111:role/crewlet/acme/crewlet-acme-broker"

// company is acme with AWS, two servers, two tool servers and a model.
func company() *config.Company {
	c := acme()
	c.Integrations.AWS = &config.AWS{Enabled: true,
		Provisioning: &config.AWSProvisioning{Slug: "acme", HomeRegion: "us-east-2",
			Connection: awsConnection}}
	c.Integrations.SSH = &config.SSH{Enabled: true, Hosts: []config.SSHHost{
		{ID: "web-1", Address: "9.9.9.9"}, {ID: "db-1", Address: "10.0.0.5"}}}
	c.MCPServers = []config.MCPServer{
		{Name: "tickets", Transport: config.TransportHTTP, URL: "https://mcp.tickets.example/mcp"},
		{Name: "files", Transport: config.TransportStdio, Command: "files-mcp"},
	}
	c.Providers.LLM = map[string]config.LLMProvider{"main": {Harness: config.HarnessClaudeCode, Model: "claude-opus-5-5"}}
	return c
}

func hostDigest(t *testing.T, c *config.Company, id string) string {
	t.Helper()
	h, ok := c.Integrations.SSH.Host(id)
	if !ok {
		t.Fatalf("no host %s", id)
	}
	return ssh.HostDigest(h)
}

// records is every record source answering about acme, each carrying an
// email address where the real record can, to prove none is read.
func records(t *testing.T, c *config.Company) gather.Sources {
	expiry, failed := now.Add(3*24*time.Hour), now.Add(-time.Hour)
	nodes := fakeNodes{{
		MCP: []coord.MCPServerStatus{{Server: "files", Failed: 1, DownSince: failed, Error: "atlas-error-canary"}},
		Models: []coord.ModelStatus{{Key: "main", LastAnswer: now.Add(-2 * time.Hour),
			LastFailure: &coord.ModelFailure{At: failed, Said: "atlas-said-canary"},
			HostLogin:   &coord.HostLogin{Account: "owner@acme.example"}}},
	}}
	tools := fakeTools{
		listings: []coord.MCPListing{
			{Server: "tickets", Node: "n0", Epoch: 1, At: now.Add(-time.Minute),
				Info: &coord.MCPServerInfo{Name: "Tickets", Version: "2.4.1"}, Instructions: "atlas-instructions-canary",
				Tools: []coord.MCPListedTool{{Name: "search", Description: "atlas-description-canary"}, {Name: "create"}}},
			{Server: "tickets", Node: "n0", Epoch: 0, At: now, Info: &coord.MCPServerInfo{Name: "Tickets", Version: "1.0.0"}},
		},
		grants: []coord.OAuthGrant{{Name: "tickets", Issuer: "https://auth.tickets.example", Expiry: &expiry,
			By: "ops@acme.example"}},
	}
	return gather.Sources{
		Log:    fakeLog{},
		Gitlet: &fakeGitlet{page: 10},
		Integrations: fakeIntegrations{
			{Kind: integration.KindAWS, Endpoint: "https://hooks.acme.example", Outcome: integration.OutcomeBlocked,
				LastAttemptAt: now.Add(-time.Hour), RequestedBy: integration.Requester{Name: "ops@acme.example"}},
		},
		SeatAccess: fakeLedger{integration.KindAWS: {
			"sre": {Kind: integration.KindAWS, Handle: "sre", Name: "sre@acme.example",
				Account: &seataccess.Account{ID: "u-1", Name: "sre@acme.example"},
				Lanes: map[seataccess.Lane]seataccess.LaneRecord{"account": {
					Observed:   seataccess.Observed{Exists: true, Enabled: true, Level: "edit", Account: "sre@acme.example"},
					ObservedAt: now.Add(-time.Hour)}}},
		}},
		Listings: tools, SignIns: tools,
		Nodes: nodes, NodeStatuses: nodes,
		ServerTests: fakeTests{
			{Host: "db-1", HostDigest: hostDigest(t, c, "db-1"), At: failed, OK: false, By: "ops@acme.example"},
			{Host: "web-1", HostDigest: "a-digest-of-settings-since-changed", At: failed, OK: false},
		},
		AccessLog: fakeAccess{use: []accessdomain.HostUse{
			{Host: "web-1", Handle: "sre", Week: 4, Month: 9, Last: now.Add(-3 * time.Hour)},
		}},
		Alarms: fakeAlarms{
			{Kind: statelog.KindMCPOAuthExpiring, Entries: []statelog.AlarmEntry{{Key: "tickets", Since: failed,
				Detail: "atlas-alarm-canary"}}},
			{Kind: statelog.KindLLMLimit, Entries: []statelog.AlarmEntry{{Key: "a-model-nobody-declares"}}},
			{Kind: statelog.KindCodeRefsNearLimit, Entries: []statelog.AlarmEntry{{Key: "tickets"}}},
		},
		Usage: fakeUsage{
			spend: []usage.SpendRow{{Day: "2026-11-10", Handle: "sre", Tokens: usage.Tokens{ProviderKey: "main", Calls: 7}}},
			calls: map[string][]usage.ServerToolCallsRow{"tickets": {{Tool: "search", Handle: "sre", Calls: 5,
				LastAt: now.Add(-time.Hour)}}},
		},
	}
}

func read(t *testing.T, c *config.Company, src gather.Sources) gather.Answer {
	t.Helper()
	return gather.Read(context.Background(), src, gather.Request{Company: c, Revision: "r1", Asker: asker, Now: now})
}

func signalsOf(e atlas.Entry) []atlas.SignalKind {
	var out []atlas.SignalKind
	for _, s := range e.Signals {
		out = append(out, s.Kind)
	}
	return out
}

// WHAT THE ENGINE'S RECORDS SAY JOINS THE ENTRY IT IS ABOUT: an integration's
// inbound address and standing on its account, the agents holding accounts
// there, a tool server's own name, version and sign-in as a live node listed
// them (a listing from a node's previous epoch counts for nothing, however
// new), the health the nodes beat, a server's current test, and each entry's
// use.
func TestRecordsJoinTheEntryTheyAreAbout(t *testing.T) {
	t.Parallel()
	c := company()
	a := read(t, c, records(t, c))
	find := func(k atlas.Kind, key string) atlas.Entry {
		t.Helper()
		e, ok := a.View.Find(atlas.MustRef(k, key).ID())
		if !ok {
			t.Fatalf("%s %s is not in the atlas", k, key)
		}
		return e
	}
	value := func(e atlas.Entry, f atlas.Fact) string {
		for _, v := range e.Facts {
			if v.Fact == f {
				return v.Value.Text
			}
		}
		return ""
	}
	cf := find(atlas.KindAccount, "aws/111111111111")
	if value(cf, atlas.FactInboundURL) != "https://hooks.acme.example" {
		t.Errorf("AWS's inbound address: %+v", cf.Facts)
	}
	if got := cf.Signals; len(got) != 1 || got[0].Kind != atlas.SignalIntegrationBlocked || got[0].Audience != atlas.AudienceAdmins {
		t.Errorf("AWS's signals: %+v, want one for administrators", got)
	}
	if len(cf.Holders) != 1 || cf.Holders[0].Seat != "sre" || cf.Holders[0].Level != "edit" {
		t.Errorf("the agents holding an AWS account: %+v", cf.Holders)
	}
	tickets := find(atlas.KindToolServer, "mcp/tickets")
	for f, want := range map[atlas.Fact]string{atlas.FactServerName: "Tickets", atlas.FactServerVersion: "2.4.1",
		atlas.FactToolCount: "2", atlas.FactOAuthIssuer: "https://auth.tickets.example"} {
		if got := value(tickets, f); got != want {
			t.Errorf("the tickets server's %s is %q, want %q", f, got, want)
		}
	}
	if got := signalsOf(tickets); !slices.Equal(got, []atlas.SignalKind{atlas.SignalSignInExpiring,
		atlas.SignalStandingAlarm}) || tickets.Signals[1].Alarm != string(statelog.KindMCPOAuthExpiring) {
		t.Errorf("a sign-in lapsing in three days and its standing alarm, and no alarm about something else: %v", got)
	}
	if len(tickets.Use) != 1 || tickets.Use[0].Month != 5 || tickets.NotUsedRecently {
		t.Errorf("the tickets server's use: %+v, quiet %v", tickets.Use, tickets.NotUsedRecently)
	}
	files := find(atlas.KindToolServer, "mcp/files")
	if got := signalsOf(files); !slices.Equal(got, []atlas.SignalKind{atlas.SignalToolServerDown}) || !files.NotUsedRecently {
		t.Errorf("a tool server with a failed instance and no calls: %v, quiet %v", got, files.NotUsedRecently)
	}
	model := find(atlas.KindModel, "llm/main")
	if got := signalsOf(model); !slices.Equal(got, []atlas.SignalKind{atlas.SignalModelFailing}) {
		t.Errorf("a model whose last call failed after its last answer: %v", got)
	}
	if len(model.Use) != 1 || model.Use[0].Week != 7 {
		t.Errorf("the model's use: %+v", model.Use)
	}
	db, web := find(atlas.KindHost, "ssh/db-1"), find(atlas.KindHost, "ssh/web-1")
	if got := signalsOf(db); !slices.Equal(got, []atlas.SignalKind{atlas.SignalServerTestFailed}) {
		t.Errorf("a server whose current test failed: %v", got)
	}
	if len(web.Signals) != 0 {
		t.Errorf("a test of settings since changed raised %v", signalsOf(web))
	}
	if web.NotUsedRecently || !db.NotUsedRecently || web.Use[0].Seats[0] != "sre" {
		t.Errorf("the servers' use: web %+v, db quiet %v", web.Use, db.NotUsedRecently)
	}
	for _, cov := range a.Coverage {
		if !cov.Complete {
			t.Errorf("%s was not read in full: %s", cov.Source, cov.Reason)
		}
	}
}

// staleNodes is fakeNodes whose records were written at another presence
// epoch than the one each node holds now: a node that restarted and has not
// written its record yet.
type staleNodes struct{ fakeNodes }

func (s staleNodes) NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord,
	error) {
	records, err := s.fakeNodes.NodeStatusRecords(ctx, read)
	for i := range records {
		records[i].Epoch++
	}
	return records, err
}

// unreadNodes is fakeNodes whose status records cannot be read.
type unreadNodes struct{ fakeNodes }

func (unreadNodes) NodeStatusRecords(context.Context, coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	return nil, errors.New("records unavailable")
}

// A SERVER'S CURRENT TEST IS THE ONE WRITTEN LAST, WHATEVER CLOCK PRESSED IT:
// of two authorities' tests of one server, the one written last passed but
// was pressed through a node whose clock is an hour behind the other's
// failure. The server raises no failed test: picked by its stamp, the stale
// failure would stand.
//
// Mutation: pick by At again, and db-1 raises a failed test.
func TestAServersCurrentTestIsTheOneWrittenLast(t *testing.T) {
	t.Parallel()
	c := company()
	src := records(t, c)
	digest := hostDigest(t, c, "db-1")
	src.ServerTests = fakeTests{
		{Host: "db-1", Authority: "SHA256:current", HostDigest: digest, At: now.Add(-2 * time.Hour), OK: true,
			Version: 9},
		{Host: "db-1", Authority: "SHA256:staged", HostDigest: digest, At: now.Add(-time.Hour), OK: false,
			Version: 7},
	}
	db, ok := read(t, c, src).View.Find(atlas.MustRef(atlas.KindHost, "ssh/db-1").ID())
	if !ok {
		t.Fatal("db-1 is not in the atlas")
	}
	if got := signalsOf(db); slices.Contains(got, atlas.SignalServerTestFailed) {
		t.Errorf("db-1 raised %v from a failure written before its passing test", got)
	}
}

// A NODE'S STATUS RECORD COUNTS ONLY AT ITS PRESENCE'S EPOCH, AND ONE NOT READ
// IS SAID. What a node says of its tools and its models joins the entries only
// while the node holds its presence at the epoch the record was written under:
// an earlier incarnation's record — a failed tool server, a failing model —
// raises nothing, though the node is still drawn from its presence. And records
// the store could not answer leave the same entries unjudged and the nodes'
// source said to be read in part, never whole.
//
// Mutations: join the records by node alone, or drop the records' read error,
// and this is red.
func TestANodesRecordCountsOnlyAtItsEpochAndAnUnreadOneIsSaid(t *testing.T) {
	t.Parallel()
	c := company()
	base := records(t, c)
	nodes := base.NodeStatuses.(fakeNodes)
	for name, statuses := range map[string]gather.NodeStatuses{
		"an earlier epoch's record": staleNodes{nodes}, "unreadable records": unreadNodes{nodes},
	} {
		src := base
		src.NodeStatuses = statuses
		a := read(t, c, src)
		for _, key := range []struct {
			kind atlas.Kind
			key  string
		}{{atlas.KindToolServer, "mcp/files"}, {atlas.KindModel, "llm/main"}} {
			e, ok := a.View.Find(atlas.MustRef(key.kind, key.key).ID())
			if !ok {
				t.Fatalf("%s: %s is not in the atlas", name, key.key)
			}
			for _, s := range e.Signals {
				if s.Kind == atlas.SignalToolServerDown || s.Kind == atlas.SignalModelFailing {
					t.Errorf("%s: %s raised %s off a record no reader counts", name, key.key, s.Kind)
				}
			}
		}
		if _, ok := a.View.Find(atlas.MustRef(atlas.KindHost, "crewlet/n0").ID()); !ok {
			t.Errorf("%s: the live node is not drawn from its presence", name)
		}
		i := slices.IndexFunc(a.Coverage, func(c gather.Coverage) bool { return c.Source == gather.SourceNodes })
		unread := name == "unreadable records"
		if i < 0 || a.Coverage[i].Complete == unread {
			t.Errorf("%s: the nodes' source reads %+v, want complete %v", name, a.Coverage, !unread)
		} else if unread && !strings.Contains(a.Coverage[i].Reason, "records unavailable") {
			t.Errorf("%s: the nodes' source says %q, want the records' error", name, a.Coverage[i].Reason)
		}
	}
}

// AN EMAIL ADDRESS IN A RECORD IS NEVER READ: a vendor account's name, the
// account an agent's lane observed, who signed a tool server in, who ran a
// test, a model plan's sign-in account and who asked for an integration all
// carry one, and none reaches the atlas. Nor does a tool server's
// instructions, a tool's description or an error a node beat.
func TestAnEmailAddressInARecordIsNeverRead(t *testing.T) {
	t.Parallel()
	c := company()
	out, err := json.Marshal(read(t, c, records(t, c)))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"@acme.example", "atlas-instructions-canary", "atlas-description-canary",
		"atlas-error-canary", "atlas-said-canary", "atlas-alarm-canary"} {
		if strings.Contains(string(out), leak) {
			t.Errorf("%q reached the atlas", leak)
		}
	}
}

// A USE THAT WAS NOT READ IS UNKNOWN, NOT ZERO: with the usage history
// unreadable no tool server or model is said to be unused, and the read says
// which source it could not read.
func TestAUseThatWasNotReadIsUnknown(t *testing.T) {
	t.Parallel()
	c := company()
	src := records(t, c)
	src.Usage = fakeUsage{err: errors.New("estate unavailable")}
	src.AccessLog = fakeAccess{err: errors.New("estate unavailable")}
	a := read(t, c, src)
	for _, e := range a.View.Entries {
		if e.NotUsedRecently {
			t.Errorf("%s is said to be unused with its use unread", e.Ref)
		}
	}
	for _, name := range []gather.SourceName{gather.SourceUsage, gather.SourceAccessLog} {
		i := slices.IndexFunc(a.Coverage, func(c gather.Coverage) bool { return c.Source == name })
		if i < 0 || a.Coverage[i].Complete || !strings.Contains(a.Coverage[i].Reason, "estate unavailable") {
			t.Errorf("an unread %s: %+v", name, a.Coverage)
		}
	}
}

// BenchmarkRead is the full read of a realistic company: 100 agent seats, 15
// integrations each holding an account for every seat, 50 servers, 30 tool
// servers, 10 models, 300 Gitlet repositories each with 4 checks, and a month
// of use on every channel.
func BenchmarkRead(b *testing.B) {
	c, src := realistic(b)
	req := gather.Request{Company: c, Revision: "r1", Asker: asker, Now: now}
	b.ReportAllocs()
	var entries int
	for b.Loop() {
		a := gather.Read(context.Background(), src, req)
		entries = len(a.View.Entries)
	}
	b.ReportMetric(float64(entries), "entries")
}

func realistic(tb testing.TB) (*config.Company, gather.Sources) {
	tb.Helper()
	c := company()
	c.Integrations.SSH.Hosts = nil
	for i := range 50 {
		c.Integrations.SSH.Hosts = append(c.Integrations.SSH.Hosts,
			config.SSHHost{ID: fmt.Sprintf("srv-%02d", i), Address: fmt.Sprintf("10.0.%d.%d", i/250, i%250+1)})
	}
	c.MCPServers = nil
	for i := range 30 {
		c.MCPServers = append(c.MCPServers, config.MCPServer{Name: fmt.Sprintf("tools-%02d", i),
			Transport: config.TransportHTTP, URL: fmt.Sprintf("https://mcp-%02d.tools.example/mcp", i)})
	}
	c.Providers.LLM = map[string]config.LLMProvider{}
	for i := range 10 {
		c.Providers.LLM[fmt.Sprintf("model-%d", i)] = config.LLMProvider{Harness: config.HarnessClaudeCode, Model: "claude-opus-5-5"}
	}
	seats := make([]string, 100)
	for i := range seats {
		seats[i] = fmt.Sprintf("seat-%03d", i)
	}
	ledger := fakeLedger{}
	for _, k := range integration.Kinds {
		ledger[k] = map[string]seataccess.Record{}
		for _, s := range seats {
			ledger[k][s] = seataccess.Record{Kind: k, Handle: s, Lanes: map[seataccess.Lane]seataccess.LaneRecord{
				"account": {Observed: seataccess.Observed{Exists: true, Enabled: true, Level: "read"}, ObservedAt: now}}}
		}
	}
	var tools fakeTools
	var health []coord.MCPServerStatus
	calls := map[string][]usage.ServerToolCallsRow{}
	for _, m := range c.MCPServers {
		tools.listings = append(tools.listings, coord.MCPListing{Server: m.Name, Node: "n0", Epoch: 1, At: now,
			Info: &coord.MCPServerInfo{Name: m.Name, Version: "1.0.0"}, Tools: make([]coord.MCPListedTool, 20)})
		health = append(health, coord.MCPServerStatus{Server: m.Name, Started: 3})
		for _, s := range seats[:40] {
			calls[m.Name] = append(calls[m.Name], usage.ServerToolCallsRow{Tool: "search", Handle: s, Calls: 30, LastAt: now})
		}
	}
	var hostUse []accessdomain.HostUse
	for _, h := range c.Integrations.SSH.Hosts {
		for _, s := range seats[:20] {
			hostUse = append(hostUse, accessdomain.HostUse{Host: h.ID, Handle: s, Week: 3, Month: 12, Last: now})
		}
	}
	var spend []usage.SpendRow
	for day := range 30 {
		label := now.AddDate(0, 0, -day).Format(time.DateOnly)
		for _, s := range seats {
			spend = append(spend, usage.SpendRow{Day: label, Handle: s,
				Tokens: usage.Tokens{ProviderKey: fmt.Sprintf("model-%d", day%10), Calls: 40}})
		}
	}
	repos := make([]gitlet.RepoSummary, 0, 300)
	for i := range 300 {
		r := repo(fmt.Sprintf("repo-%03d", i))
		r.LastPushAt = now.Add(-time.Duration(i) * time.Hour)
		repos = append(repos, r)
	}
	source := &fakeGitlet{repos: repos, page: 500, checksPerRepo: 4}
	return c, gather.Sources{Gitlet: source, Integrations: fakeIntegrations{}, SeatAccess: ledger, Listings: tools, SignIns: tools,
		Nodes: fakeNodes{{MCP: health}}, NodeStatuses: fakeNodes{{MCP: health}}, ServerTests: fakeTests{},
		AccessLog: fakeAccess{use: hostUse}, Usage: fakeUsage{spend: spend, calls: calls}}
}

// fakeLog is the atlas's own log: the claims it answers, or its error.
type fakeLog struct {
	claims []atlas.Claim
	err    error
}

func (l fakeLog) Live(context.Context, statelog.Freshness) (atlasdomain.Live, error) {
	if l.err != nil {
		return atlasdomain.Live{}, l.err
	}
	return atlasdomain.Live{Claims: l.claims, Complete: true,
		Position: statelog.Unpack(atlasdomain.Domain{}.Stream().Name, int64(len(l.claims)))}, nil
}

// WHAT PEOPLE RECORDED FOLDS INTO EVERY READ, beside what the engine computes,
// and the answer hands the claims back for a writer that decides on them; a
// log that cannot be read is reported as unread and the rest still answers.
//
// Mutation: leave the log's claims out of the fold and the service is never
// shown.
func TestWhatPeopleRecordedFoldsIntoTheRead(t *testing.T) {
	t.Parallel()
	c := company()
	service := atlas.MustRef(atlas.KindService, "checkout-api")
	added, err := atlas.Exists(service, atlas.PersonSource("ana"), now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	added.Position = 1
	sources := records(t, c)
	sources.Log = fakeLog{claims: []atlas.Claim{added}}
	a := gather.Read(context.Background(), sources, gather.Request{Company: c, Revision: "r1", Now: now})
	if _, ok := a.View.Find(service.ID()); !ok || len(a.Recorded) != 1 || a.RecordedAt.Packed() != 1 {
		t.Errorf("a person's entry folded %v, the answer handed back %d claims at %v", ok, len(a.Recorded),
			a.RecordedAt)
	}
	if !a.Complete(gather.SourceLog) {
		t.Error("the log's coverage says it was not read in full")
	}
	sources.Log = fakeLog{err: errors.New("no data node answered")}
	a = gather.Read(context.Background(), sources, gather.Request{Company: c, Revision: "r1", Now: now})
	if a.Complete(gather.SourceLog) || len(a.View.Entries) == 0 {
		t.Errorf("an unreadable log reads complete %v with %d entries; want it unread and the rest shown",
			a.Complete(gather.SourceLog), len(a.View.Entries))
	}
}

// AN AGENT'S CLAIM IS AGED ON THE ATLAS LOG'S CLOCK, the one that stamped it,
// never on the reading node's (ADR-0210): on a node an hour ahead, a claim half
// an hour short of each window by the log neither goes stale nor lapses, and
// the answer hands back the reading it was folded on.
//
// Mutation: fold on req.Now and both go an hour early.
func TestAnAgentsClaimLapsesOnTheAtlasLogsClock(t *testing.T) {
	t.Parallel()
	c := company()
	service := atlas.MustRef(atlas.KindService, "checkout-api")
	stamped := now.Add(-400 * 24 * time.Hour) // the broker's instant, as the applier stored it
	seen, err := atlas.Exists(service, atlas.AgentSource("sre", "run-1", atlas.EvidenceCall), stamped)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		window time.Duration
		want   atlas.State
	}{{atlas.StaleAfter, atlas.StateDiscovered}, {atlas.LapseAfter, atlas.StateStale}} {
		onLog := coord.LogAt(stamped.Add(tc.window - 30*time.Minute))
		sources := records(t, c)
		sources.Log = fakeLog{claims: []atlas.Claim{seen}}
		a := gather.Read(context.Background(), sources, gather.Request{Company: c, Revision: "r1",
			Now: onLog.At().Add(time.Hour), Clock: onLog})
		e, ok := a.View.Find(service.ID())
		if !ok || e.State != tc.want {
			t.Errorf("half an hour short of %s by the log, on a node an hour ahead, the claim reads %q "+
				"(shown %v), want %q", tc.window, e.State, ok, tc.want)
		}
		if !a.Clock.At().Equal(onLog.At()) {
			t.Errorf("the answer hands back the reading %v, want the %v it was folded on", a.Clock.At(), onLog.At())
		}
	}
}

// EVERY CLAIM A RECORD SOURCE DERIVES IS OF AN ENTRY ITS SOURCE IS SAID TO
// DESCRIBE (gather.SourceName.Claims). A write to the atlas waits on a source
// that could not be read only where that answers true for an entry it
// touches, so a source that states a fact of an entry outside its answer
// would let a write land beside a fact it never saw.
//
// Mutation: narrow atlas.Record.Claims for any family (answer false for a
// tool server, a Gitlet check, the fleet's broker) and this names the entry.
func TestARecordSourceClaimsOnlyTheEntriesItIsSaidToDescribe(t *testing.T) {
	c := company()
	src := records(t, c)
	src.Gitlet = &fakeGitlet{repos: []gitlet.RepoSummary{repo("web")}, page: 10}
	a := read(t, c, src)
	family := map[atlas.Record]gather.SourceName{
		atlas.RecordGitlet: gather.SourceGitlet, atlas.RecordIntegrations: gather.SourceIntegrations,
		atlas.RecordToolServers: gather.SourceToolServers, atlas.RecordFleet: gather.SourceNodes,
	}
	seen := map[gather.SourceName]int{}
	for _, e := range a.View.Entries {
		for _, s := range e.Sources {
			if s.Kind != atlas.SourceRecords {
				continue
			}
			name, stated := family[atlas.Record(s.Name)]
			if !stated {
				t.Errorf("%s holds a claim from the %s records, a family no source is said to state facts from",
					e.Ref, s.Name)
				continue
			}
			seen[name]++
			if !slices.ContainsFunc(e.Members, name.Claims) {
				t.Errorf("the %s source claims %s, an entry it is not said to describe", name, e.Ref)
			}
			if !name.StatesFacts() {
				t.Errorf("the %s source claims %s and is said to state no fact", name, e.Ref)
			}
		}
	}
	for _, name := range family {
		if seen[name] == 0 {
			t.Errorf("this read holds no claim from the %s source, so its entries were not checked", name)
		}
	}
	// A SOURCE OF HEALTH AND USE STATES NOTHING, of any entry.
	for _, name := range []gather.SourceName{gather.SourceSeatAccess, gather.SourceServerTests,
		gather.SourceAccessLog, gather.SourceUsage, gather.SourceAlarms} {
		if name.StatesFacts() {
			t.Errorf("the %s source is said to state facts, and its read only joins health and use", name)
		}
	}
}
