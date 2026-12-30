package capability

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
	sshint "github.com/crewlet/crewlet/internal/ssh"
)

// Version is the snapshot shape this build writes. A snapshot evolves by
// addition only, so an older one decodes into this shape. Version 2 added the
// seat's boxes, so a baseline below it never told them ([Snapshot.Boxes]).
// Version 3 added the permissions the seat's app holds outside its
// grant, at the level it holds each ([Integration.AppHolds]), which "Your
// access" says and no change does. Version 4 added the grants a seat's
// credential holds beside its level ([Integration.Grants]).
const Version = 4

// grantsFrom is the first version whose snapshots hold the seat's grants.
const grantsFrom = 4

// boxesFrom is the first version whose snapshots hold the seat's boxes.
const boxesFrom = 2

// Setup step origins ([SetupStep.From]).
const (
	SetupFromCompany = "company"
	SetupFromSeat    = "seat"
)

// Words is how one lane's grants read in its vendor's own terms: its levels,
// its permissions and the names of its scope entries.
type Words struct {
	// Fixed is the levels as this build or the file of a module words them, and Named
	// as the vendor's side did, which goes first and is somebody else's words.
	Fixed, Named []seataccess.Level
	Permissions  []seataccess.PermissionSpec
	ScopeNames   map[string]string
}

// WordsOf is lane's words as c's build and modules know them with no session: the
// levels its vendor fixes ([seataccess.KnownLevels]) and the permissions its catalog
// declares. A level the vendor lists live is named by its id unless the
// caller hands in what a sync recorded ([RecordedWords]) or an offer read now
// ([OfferedWords]).
func WordsOf(c *config.Company, kind integration.Kind, lane seataccess.Lane) Words {
	var w Words
	w.Fixed, _ = seataccess.KnownLevels(c, kind, lane)
	if v, ok := seataccess.VendorOf(c, kind); ok {
		if spec, ok := v.Catalog().Lane(lane); ok {
			w.Permissions = spec.Permissions
		}
	}
	return w
}

// RecordedWords is lane's words with the vendor's own names its last writing
// sync recorded for the seat's grant ([seataccess.LaneRecord.Words]) ahead of
// the ones this build fixes: what a turn is told, with no vendor asked.
func RecordedWords(c *config.Company, kind integration.Kind, lane seataccess.Lane, rec *seataccess.GrantWords) Words {
	w := WordsOf(c, kind, lane)
	if rec != nil {
		if rec.Level != nil {
			w.Named = []seataccess.Level{*rec.Level}
		}
		w.ScopeNames = maps.Clone(rec.ScopeNames)
	}
	return w
}

// OfferedWords is lane's words as an offer read from its vendor names them,
// ahead of the ones this build fixes.
func OfferedWords(c *config.Company, kind integration.Kind, offer seataccess.Options) Words {
	w := WordsOf(c, kind, offer.Lane)
	w.Named = slices.Concat(offer.Levels, offer.UnlistedLevels)
	w.ScopeNames = maps.Clone(offer.ScopeNames)
	if len(offer.Permissions) > 0 {
		w.Permissions = offer.Permissions
	}
	return w
}

// ToolServer is one MCP server the seat reaches, with its tools by the level
// each runs at, as the seat's tool surface holds them.
type ToolServer struct {
	Server  string   `json:"server"`
	Allow   []string `json:"allow"`
	Approve []string `json:"approve"`
	Blocked []string `json:"blocked"`

	// Default is the level of every tool the lists do not name, empty where
	// each such tool runs at the level its server's hints give it.
	Default string `json:"default,omitempty"`

	// More is how many named tools past the shown ones the server's lists
	// hold, and ToolsDigest the digest of all three lists whole, both set
	// only where a list is folded ([MaxTools]).
	More        int    `json:"more,omitempty"`
	ToolsDigest string `json:"tools_digest,omitempty"`
}

// Input is everything a seat's snapshot is read from.
type Input struct {
	// Company is the active document, and Handle the seat's.
	Company *config.Company
	Handle  string

	// Observed is what each lane's last sync found at the vendor for the
	// seat (the access ledger's record); a lane absent here holds no account.
	Observed map[seataccess.Lane]seataccess.Observed

	// Words is each lane's vendor words; a lane absent here reads [WordsOf].
	Words map[seataccess.Lane]Words

	// Tools is the seat's MCP servers and their tools' levels.
	Tools []ToolServer

	// Boxes is every box the seat's executor can run in, as the document
	// places it and its image was last observed.
	Boxes []Box
}

// Box cells ([Box.Cell]): config's placements, as a snapshot's JSON spells
// them.
const (
	CellDirect     = string(config.PlacementDirect)
	CellContainer  = string(config.PlacementContainer)
	CellKubernetes = string(config.PlacementKubernetes)
)

// Cells is every cell a box runs in, which bounds a snapshot's boxes: derived
// from config.Placements, so a cell the document accepts is never one a
// snapshot drops.
var Cells = func() []string {
	out := make([]string, len(config.Placements))
	for i, p := range config.Placements {
		out[i] = string(p)
	}
	return out
}()

// Box is one box the seat's executor runs in: where it runs, the memory it is
// held to, and what its image holds where a run has read it.
type Box struct {
	Cell string `json:"cell"`

	// MemoryBytes is the memory the box is held to, 0 where neither the
	// document nor a run has said.
	MemoryBytes int64 `json:"memory_bytes,omitempty"`

	// Observed is whether a run read the box as it is configured now;
	// Browser and ContainerRuntime say what it found, empty for none.
	Observed         bool   `json:"observed,omitempty"`
	Browser          string `json:"browser,omitempty"`
	ContainerRuntime string `json:"container_runtime,omitempty"`
}

// Integration is one lane the seat is granted.
type Integration struct {
	Kind string `json:"kind"`
	Lane string `json:"lane"`

	// On is whether the seat's account exists and is active: granted and not
	// on is an account still being made, or one turned off at the vendor.
	On bool `json:"on"`

	// Shared is whether the seat acts there through the company's connection,
	// with no account of its own.
	Shared bool `json:"shared"`

	Level     string `json:"level,omitempty"`
	LevelName string `json:"level_name,omitempty" untrusted:"name"`
	LevelNote string `json:"level_note,omitempty" untrusted:"fence"`

	// LevelFixed is whether LevelName and LevelNote are this build's own words or an
	// installed module's file's. Any other the vendor's side chose, and a line quotes
	// them ([Integration.levelSaid]).
	LevelFixed bool `json:"level_fixed"`

	// Permissions is the permissions in effect, by key; PermissionNames
	// every permission the vendor offers, by key, so a renderer can say
	// what is not granted.
	Permissions     map[string]string `json:"permissions,omitempty"`
	PermissionNames map[string]string `json:"permission_names,omitempty"`

	// AppHolds is the offered permissions the seat's app holds and its
	// grant leaves out, by key, each at the level the app holds it: a grant up
	// to that level waits on no owner at the vendor, and one past it does. The
	// app's registration is not the seat's access, so it is never a change.
	AppHolds map[string]string `json:"app_holds,omitempty"`

	Scope       []string          `json:"scope,omitempty"`
	ScopeLabels map[string]string `json:"scope_labels,omitempty" untrusted:"name"`

	// ScopeMore is how many scope entries past the shown ones the seat
	// holds, and ScopeDigest the digest of the whole scope, both set only
	// where the list is folded ([MaxScope]).
	ScopeMore   int    `json:"scope_more,omitempty"`
	ScopeDigest string `json:"scope_digest,omitempty"`

	// Tool is [seataccess.ToolState], and Pending the grants requested and
	// not in effect yet, as sorted `key:access` entries joined by commas.
	Tool    string `json:"tool"`
	Pending string `json:"pending"`

	// Commands is, for SSH, the read commands each host in Scope admits, as
	// the seat types them ([sshint.ReadCommands]).
	Commands []HostCommands `json:"commands,omitempty"`

	// GrantTerms is how the seat reads what a connected module grants beside a
	// level, nil where it grants nothing. The engine knows its own integrations'.
	GrantTerms *seataccess.GrantTerms `json:"grant_terms,omitempty"`

	// Grants is each permission the seat's credential holds beside its
	// level, as the last sync read it back, in the vendor's own name with
	// where it applies and when it lapses: `"Origin Write" on example.com
	// until 2026-11-15 18:00 UTC`. Sorted.
	Grants []string `json:"grants,omitempty" untrusted:"name"`

	// GrantsMore is how many grants past the shown ones the credential holds, and
	// GrantsDigest the digest of them all, each with its whole scope and without when
	// it lapses, set only where a grant is folded ([MaxGrants]) or its scope is.
	GrantsMore   int    `json:"grants_more"`
	GrantsDigest string `json:"grants_digest,omitempty"`
}

// HostCommands is the read commands one SSH host's allowlist admits, in its
// order, and how many past the shown ones it holds ([MaxCommands]).
type HostCommands struct {
	Host string   `json:"host"`
	Run  []string `json:"run"`
	More int      `json:"more,omitempty"`
}

// Policy is one company policy: the digest of its whole text, and as much of
// the text as a change line can show ([PolicyExcerptBytes]).
type Policy struct {
	Digest string `json:"digest"`
	Text   string `json:"text"`
}

// SetupStep is one box setup step the seat's runs get: where it is declared,
// its name, and the digest of its brief (never its files or commands).
type SetupStep struct {
	From  string `json:"from"`
	Name  string `json:"name"`
	Brief string `json:"brief,omitempty"`
}

// Snapshot is what one seat can reach now.
type Snapshot struct {
	V            int           `json:"v"`
	Integrations []Integration `json:"integrations"`
	NotGranted   []string      `json:"not_granted"`
	MCP          []ToolServer  `json:"mcp"`
	Policies     []Policy      `json:"policies"`
	Setup        []SetupStep   `json:"setup"`
	Boxes        []Box         `json:"boxes"`

	// Names is what each connected module among the lanes here is called. The
	// engine's own integrations are called what they always are.
	Names map[string]string `json:"names,omitempty"`

	// MCPMore, PoliciesMore and SetupMore are how many entries past the
	// shown ones each list holds, and the digests are of each whole list,
	// set only where it is folded. Compact is how far the snapshot was
	// shortened to fit [MaxSnapshotBytes]: 0 not at all.
	MCPMore        int    `json:"mcp_more,omitempty"`
	MCPDigest      string `json:"mcp_digest,omitempty"`
	PoliciesMore   int    `json:"policies_more,omitempty"`
	PoliciesDigest string `json:"policies_digest,omitempty"`
	SetupMore      int    `json:"setup_more,omitempty"`
	SetupDigest    string `json:"setup_digest,omitempty"`
	Compact        int    `json:"compact,omitempty"`
}

// Take reads the seat's snapshot from in. Pure: the same input is the same
// snapshot, byte for byte.
func Take(in Input) Snapshot {
	s := Snapshot{V: Version, Integrations: []Integration{}, NotGranted: []string{},
		MCP: []ToolServer{}, Policies: []Policy{}, Setup: []SetupStep{}, Boxes: []Box{}}
	c := in.Company
	if c == nil {
		return s
	}
	role := roleOf(c, in.Handle)
	for _, lane := range seataccess.LanesIn(c) {
		kind := lane.Kind()
		if !c.SeatAccessConnected(string(lane.Kind())) {
			continue
		}
		if !lane.Valid() {
			if s.Names == nil {
				s.Names = map[string]string{}
			}
			s.Names[string(lane)] = seataccess.LaneNameIn(c, lane)
		}
		want, present := seataccess.DesiredOf(c, role, lane)
		if !present || !want.Enabled {
			s.NotGranted = append(s.NotGranted, string(lane))
			continue
		}
		words, ok := in.Words[lane]
		if !ok {
			words = WordsOf(c, kind, lane)
		}
		s.Integrations = append(s.Integrations,
			integrationOf(c, lane, want, in.Observed[lane], words))
	}
	s.MCP = in.Tools
	s.Policies = policiesOf(c.Policies)
	s.Setup = setupOf(c, role)
	s.Boxes = in.Boxes
	return bound(s.normal())
}

// roleOf is the agent seat with handle, or nil.
func roleOf(c *config.Company, handle string) *config.Role {
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return nil
	}
	for role := range c.EachRole() {
		if role.Kind != org.KindHuman && strings.TrimSpace(role.IdentityKey()) == handle {
			return role
		}
	}
	return nil
}

// integrationOf is one granted lane.
func integrationOf(c *config.Company, lane seataccess.Lane, want seataccess.Desired,
	have seataccess.Observed, words Words) Integration {

	out := Integration{
		Kind: string(lane.Kind()), Lane: string(lane), On: have.Exists && have.Enabled,
		Level: want.Level, Scope: want.Scope,
		Tool: string(seataccess.ToolStateOf(c, lane, want, have)),
	}
	if v, ok := seataccess.VendorOf(c, lane.Kind()); ok {
		spec, _ := v.Catalog().Lane(lane)
		// ONE THAT WORKS AS THE COMPANY has what it needs there, whatever became of its own.
		shares := spec.SharesAccount(want)
		out.Shared, out.On = spec.EngineHeld || shares, out.On || shares
		if spec.Grants && !lane.Valid() {
			out.GrantTerms = &spec.GrantTerms
		}
	}
	out.LevelName, out.LevelNote, out.LevelFixed = levelWords(want.Level, words)
	if len(words.Permissions) > 0 {
		out.PermissionNames = make(map[string]string, len(words.Permissions))
		for _, p := range words.Permissions {
			out.PermissionNames[p.Key] = p.Name
		}
	}
	var pending []string
	for key, access := range want.Permissions {
		effective := access
		if have.Ceiling != nil && have.Ceiling[key].Rank() < access.Rank() {
			effective = have.Ceiling[key]
			pending = append(pending, key+":"+string(access))
		}
		if effective != "" {
			if out.Permissions == nil {
				out.Permissions = map[string]string{}
			}
			out.Permissions[key] = string(effective)
		}
	}
	slices.Sort(pending)
	out.Pending = strings.Join(pending, ",")
	for _, p := range words.Permissions {
		if _, granted := want.Permissions[p.Key]; !granted && have.Ceiling[p.Key] != "" {
			if out.AppHolds == nil {
				out.AppHolds = map[string]string{}
			}
			out.AppHolds[p.Key] = string(have.Ceiling[p.Key])
		}
	}
	if lane == seataccess.LaneSSH {
		out.Commands = hostCommands(c, want.Scope)
	}
	out.Grants, out.GrantsMore, out.GrantsDigest = grantLines(want.Grants, have.Grants)
	for _, entry := range want.Scope {
		if name := strings.TrimSpace(words.ScopeNames[entry]); name != "" && name != entry {
			if out.ScopeLabels == nil {
				out.ScopeLabels = map[string]string{}
			}
			out.ScopeLabels[entry] = name
		}
	}
	return out
}

// grantLines is each grant the credential holds (have), with when the stored
// grant giving it (want) lapses and what one change it was asked for: what the
// seat can use now, never what is stored and not applied yet. Each name is within its
// bounds before it is quoted, so a cut never opens a quote. Where one's scope is folded,
// digest is of them all, and more how many are left out as they read like another.
func grantLines(want, have []seataccess.Grant) (lines []string, more int, digest string) {
	var whole []string
	folded := false
	for _, g := range seataccess.NormalGrants(have) {
		key := seataccess.GrantKey(g)
		if len(whole) > 0 && whole[len(whole)-1] == key {
			continue // held twice, and one grant
		}
		whole = append(whole, key)
		permission := shortened(g.Permission)
		line := seataccess.SaidID(permission)
		scope, past, _ := fold(shortenAll(g.Scope), 0, "", MaxScope)
		if len(scope) > 0 {
			line += " on " + scopeList(scope, nil)
		}
		if past > 0 {
			line += fmt.Sprintf(", and %d more", past)
		}
		folded = folded || past > 0
		var lapse *fleettime.Lapse
		permanent, target := false, ""
		for _, w := range want {
			if seataccess.GrantKey(w) != seataccess.GrantKey(g) {
				continue
			}
			if w.ExpiresAt == nil {
				permanent = true
			} else if lapse == nil || w.ExpiresAt.After(*lapse) {
				lapse, target = w.ExpiresAt, w.Target
			}
		}
		if !permanent && lapse != nil {
			line += " until " + lapse.Shown().UTC().Format("2006-01-02 15:04 UTC")
		}
		if !permanent && target != "" {
			line += ", for one change to " + target
		}
		lines = append(lines, line)
	}
	if !folded {
		return lines, 0, ""
	}
	told := sortedSet(lines)
	return told, len(lines) - len(told), listDigest(whole)
}

// levelWords is a stored level's name and note as words has them, or its id where
// they hold none, and whether they are the ones the build or a module's file fixes.
func levelWords(level string, words Words) (name, note string, fixed bool) {
	own, _, known := seataccess.Options{Levels: words.Fixed}.Level(level)
	named, _, told := seataccess.Options{Levels: words.Named}.Level(level)
	switch {
	case told:
		return named.Name, named.Note, known && named.Name == own.Name && named.Note == own.Note
	case known:
		return own.Name, own.Note, true
	}
	return level, "", false
}

// toolServers is the seat's servers, each list sorted and deduplicated.
func toolServers(in []ToolServer) []ToolServer {
	byName := map[string]ToolServer{}
	for _, s := range in {
		name := strings.TrimSpace(s.Server)
		if name == "" {
			continue
		}
		prior := byName[name]
		byName[name] = ToolServer{Server: name,
			Allow:   sortedSet(append(prior.Allow, s.Allow...)),
			Approve: sortedSet(append(prior.Approve, s.Approve...)),
			Blocked: sortedSet(append(prior.Blocked, s.Blocked...)),
			// THE STRICTER DEFAULT where two entries name one server, so a seat
			// is never told it may run more than one of them allows.
			Default:     stricter(prior.Default, s.Default),
			More:        max(prior.More, s.More),
			ToolsDigest: cmp.Or(s.ToolsDigest, prior.ToolsDigest),
		}
	}
	out := make([]ToolServer, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		out = append(out, byName[name])
	}
	return out
}

// stricter is the stricter of two default tool levels: blocked over approve
// over allow over unset.
func stricter(a, b string) string {
	rank := func(level string) int {
		return slices.Index([]string{"", string(config.MCPToolAllow), string(config.MCPToolApprove),
			string(config.MCPToolBlocked)}, level)
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// policiesOf is the company's policies, each whole with its digest.
func policiesOf(policies []string) []Policy {
	out := []Policy{}
	for _, text := range policies {
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, Policy{Digest: digestOf([]byte(text)), Text: excerpt(text)})
		}
	}
	return out
}

// setupOf is the box setup the seat's runs get: the company's steps, then the
// seat's own.
func setupOf(c *config.Company, role *config.Role) []SetupStep {
	out := []SetupStep{}
	add := func(from string, steps []config.SandboxSetupStep) {
		for _, step := range steps {
			name := strings.TrimSpace(step.Name)
			if name == "" {
				continue
			}
			s := SetupStep{From: from, Name: name}
			if brief := strings.TrimSpace(step.Brief); brief != "" {
				s.Brief = digestOf([]byte(brief))
			}
			out = append(out, s)
		}
	}
	if c.Providers.Sandbox != nil {
		add(SetupFromCompany, c.Providers.Sandbox.Setup)
	}
	if role != nil && role.Sandbox != nil {
		add(SetupFromSeat, role.Sandbox.Setup)
	}
	return out
}

// normal is s with every list sorted, which is what makes it canonical.
func (s Snapshot) normal() Snapshot {
	s.Integrations = nonNil(s.Integrations)
	s.MCP = toolServers(s.MCP)
	s.Policies = nonNil(s.Policies)
	s.Setup = nonNil(s.Setup)
	slices.SortFunc(s.Integrations, func(a, b Integration) int { return strings.Compare(a.Lane, b.Lane) })
	for i := range s.Integrations {
		s.Integrations[i].Scope = sortedSet(s.Integrations[i].Scope)
		if len(s.Integrations[i].AppHolds) == 0 {
			s.Integrations[i].AppHolds = nil
		}
		s.Integrations[i].Grants = sortedSet(s.Integrations[i].Grants)
		s.Integrations[i].Commands = slices.Clone(s.Integrations[i].Commands)
		slices.SortFunc(s.Integrations[i].Commands, func(a, b HostCommands) int { return strings.Compare(a.Host, b.Host) })
	}
	s.NotGranted = sortedSet(s.NotGranted)
	slices.SortFunc(s.Policies, func(a, b Policy) int { return strings.Compare(a.Digest, b.Digest) })
	s.Policies = slices.CompactFunc(s.Policies, func(a, b Policy) bool { return a.Digest == b.Digest })
	slices.SortFunc(s.Setup, func(a, b SetupStep) int {
		if a.From != b.From {
			return strings.Compare(a.From, b.From)
		}
		return strings.Compare(a.Name, b.Name)
	})
	s.Boxes = boxesOf(s.Boxes)
	return s
}

// boxesOf is boxes one per cell, by cell, each fact kept only where it was
// read: a box no run observed holds no image facts.
func boxesOf(boxes []Box) []Box {
	byCell := map[string]Box{}
	for _, b := range boxes {
		if b.Cell = strings.TrimSpace(b.Cell); !slices.Contains(Cells, b.Cell) {
			continue
		}
		if _, seen := byCell[b.Cell]; seen {
			continue
		}
		b.MemoryBytes = max(b.MemoryBytes, 0)
		if !b.Observed {
			b.Browser, b.ContainerRuntime = "", ""
		}
		b.Browser, b.ContainerRuntime = shortened(b.Browser), shortened(b.ContainerRuntime)
		byCell[b.Cell] = b
	}
	out := make([]Box, 0, len(byCell))
	for _, cell := range slices.Sorted(maps.Keys(byCell)) {
		out = append(out, byCell[cell])
	}
	return out
}

// nonNil is in, or an empty list for nil, so an absent list and an empty one
// encode alike.
func nonNil[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}

// sortedSet is in trimmed, sorted and deduplicated, never nil.
func sortedSet(in []string) []string {
	out := []string{}
	for _, item := range in {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// JSON is the snapshot's canonical encoding: keys sorted at every level,
// lists sorted, no HTML escaping and no trailing newline.
func (s Snapshot) JSON() []byte {
	raw, err := json.Marshal(s.normal())
	if err != nil {
		// Every field is a string, a bool, a number or a map of strings.
		panic(fmt.Sprintf("capability: encode a snapshot: %v", err))
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		panic(fmt.Sprintf("capability: re-read a snapshot: %v", err))
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(tree); err != nil {
		panic(fmt.Sprintf("capability: encode a snapshot canonically: %v", err))
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// Digest is `sha256:` and the hex SHA-256 of the access s holds: s at its
// coarsest level ([Snapshot.at]), so a shortened snapshot digests as a whole
// one does, with the fields [Diff] never compares cleared. The vendor's names
// for levels, permissions and scope entries, a level's note and whose words both
// are, an SSH host's read commands, what the seat's app holds, whose account it is,
// when a grant lapses, a module's name and words for its grants, and the
// integrations not granted are said beside the access and are never a change: one
// moving tells no change, asks for no review and leaves a pending one as it was
// measured ([Snapshot.JSON] keeps them, for the turn to say).
func (s Snapshot) Digest() string {
	access := s.at(2)
	access.NotGranted = []string{}
	for i := range access.Integrations {
		in := &access.Integrations[i]
		in.LevelName, in.LevelNote, in.PermissionNames, in.ScopeLabels = "", "", nil, nil
		in.LevelFixed = false
		in.Commands, in.AppHolds, in.Shared = nil, nil, false
	}
	return digestOf(access.JSON())
}

// name is what a lane is called.
func (s Snapshot) name(lane string) string {
	return nameOr(s.Names[lane], seataccess.LaneName(seataccess.Lane(lane)))
}

// Parse reads a snapshot written by [Snapshot.JSON], as a told record holds it.
func Parse(data []byte) (Snapshot, error) {
	var s Snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return Snapshot{}, fmt.Errorf("capability: read a snapshot: %w", err)
	}
	if s.V < 1 {
		return Snapshot{}, fmt.Errorf("capability: a snapshot carries version %d: every "+
			"snapshot states its version", s.V)
	}
	return s.normal(), nil
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// hostCommands is each granted host's listed read commands, by host id.
func hostCommands(c *config.Company, hosts []string) []HostCommands {
	var out []HostCommands
	for _, id := range sortedSet(hosts) {
		if h, ok := c.Integrations.SSH.Host(id); ok {
			run, more := sshint.ListedCommands(h)
			out = append(out, HostCommands{Host: id, Run: run, More: more})
		}
	}
	return out
}
