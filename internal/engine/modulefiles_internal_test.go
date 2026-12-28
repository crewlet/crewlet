package engine

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// pictureForm is what the program writes before a picture, by what it hears of it.
func pictureForm(name, media string) string {
	return fmt.Sprintf("--b\r\nContent-Disposition: form-data; name=\"file\"; filename=%q\r\nContent-Type: %s\r\n\r\n", name, media)
}

// pictureDesk is a company whose Ada has an artifact with pictures in it, connected to a
// desk whose program sends those that an agent names as one form. Bob is another agent.
type pictureDesk struct {
	*Engine
	vendor *deskVendor
	files  *artifactWorld
	log    *receivedAccess
	store  *objstore.Store
	attach *builtin.ModuleTool
	args   map[string]any
}

func newPictureDesk(t *testing.T) *pictureDesk {
	t.Helper()
	d := &pictureDesk{vendor: &deskVendor{}, log: &receivedAccess{}}
	srv := httptest.NewServer(d.vendor)
	t.Cleanup(srv.Close)
	settings := fmt.Sprintf("integrations: {desk: {settings: {url: %q, key: \"${DESK_KEY}\"}}}\n"+
		"roles:\n  - {name: Ada, integrations: {desk: {enabled: true}}}\n  - {name: Bob}\n", srv.URL)
	d.Engine = connectedEngine(t, settings)
	d.backends.Coord = coordmem.New()
	(&standInHost{Program: asktest.Program{"plan": func(_ context.Context, q asktest.Question) (any, error) {
		var asked struct {
			Args struct {
				Ticket  string
				Picture struct{ Name, Type string }
				More    []struct{ Name, Type string }
			}
		}
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		form := []any{pictureForm(asked.Args.Picture.Name, asked.Args.Picture.Type), map[string]any{"file": "args.picture"}}
		for i, more := range asked.Args.More {
			form = append(form, "\r\n"+pictureForm(more.Name, more.Type), map[string]any{"file": fmt.Sprintf("args.more[%d]", i)})
		}
		return map[string]any{"class": "public", "to": "attach a picture to ticket " + asked.Args.Ticket, "target": "ticket_12",
			"changes": []any{map[string]any{"about": "Ticket " + asked.Args.Ticket}},
			"writes": []any{map[string]any{"method": "POST", "url": srv.URL + "/api/tickets/" + asked.Args.Ticket + "/files", "as": "company",
				"headers": map[string]any{"Content-Type": "multipart/form-data; boundary=b"},
				"body":    append(form, "\r\n--b--\r\n")}}}, nil
	}}}).on(d.Engine)
	runs(t, d.Engine, settings, moduletest.Pictures())

	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	d.store = store
	d.files = &artifactWorld{head: artifactsdomain.Head{ID: artifacts.ID(uuid.New()), Owner: "ada", OwnerKind: iam.ActorAgent,
		HeadNumber: 1, Status: artifactsdomain.StatusLive}}
	d.publishes(t, "\x89PNG one")
	d.objects = &objectStore{store: store}
	d.router = routerTo(t, estate.Backend{Artifacts: estate.ArtifactsHalf{Reader: d.files}})

	c, err := d.connection("desk")
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range builtin.ModuleTools(moduleTools{d.Engine}, routedGrowthAudit(t, d.log), turnRequesters{engine: d.Engine}, "desk", "", c.Module) {
		if tool.RawName() == "attach" {
			d.attach = tool
		}
	}
	d.args = map[string]any{"ticket": "12", "picture": d.files.phoneShot(), "reason": "They ask for it."}
	return d
}

// publishes puts the artifact on its next version, with pictures of those bytes: phone-1.png,
// phone-2.png and on.
func (d *pictureDesk) publishes(t *testing.T, pictures ...string) {
	t.Helper()
	var files []artifacts.Entry
	for i, picture := range pictures {
		o, err := d.store.Put(t.Context(), strings.NewReader(picture), 1<<20, objstore.PutMeta{})
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, artifacts.Entry{Path: fmt.Sprintf("shots/phone-%d.png", i+1), ContentType: "image/png", Object: o})
	}
	d.files.head.HeadNumber++
	d.files.version = artifactsdomain.Version{Manifest: artifacts.Manifest{Files: files}}
}

// turn is one of Ada's, for whoever it works for.
func (d *pictureDesk) turn(requester string) *turnctx.Turn {
	c := d.Company()
	return &turnctx.Turn{RunID: "run-1", Seat: c.Org.AgentSeatByHandle("ada"), Org: c.Org, Requester: requester}
}

// asks has Ada ask for it, and answers the call that waits.
func (d *pictureDesk) asks(t *testing.T) sandbox.PendingRun {
	t.Helper()
	asked, refusal := d.attach.PrepareHold(t.Context(), d.turn(""), d.args)
	if refusal != nil {
		t.Fatalf("nobody is asked: %s", refusal.Output)
	}
	held := uuid.NewString()
	if err := asked.Held(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	return sandbox.PendingRun{AgentHandle: "ada", TurnID: "t1", HeldCall: &sandbox.HeldCall{ID: held, Server: "desk",
		Raw: "attach", Tool: d.attach.Name(), Binding: asked.Binding, LapsesAt: sandbox.HeldLapseIn(d.FleetTime())}}
}

// card is what an administrator reads of the call that waits.
func (d *pictureDesk) card(t *testing.T, run sandbox.PendingRun) *growth.Card {
	t.Helper()
	card, err := d.GrowthCards().Card(t.Context(), run, d.args)
	if err != nil || card == nil {
		t.Fatalf("no card: %+v, %v", card, err)
	}
	return card
}

// allow makes the call that waits, and answers what the agent reads.
func (d *pictureDesk) allow(t *testing.T, run sandbox.PendingRun) tools.Result {
	t.Helper()
	yes := tools.WithApproval(t.Context(), tools.Approval{By: "founder", HeldID: run.HeldCall.ID, Binding: run.HeldCall.Binding})
	res, err := d.attach.CallForTurn(yes, d.turn(""), d.args)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// steps are what the access log has.
func (d *pictureDesk) steps() []growth.Step {
	var out []growth.Step
	for _, g := range d.log.growth {
		out = append(out, g.Step)
	}
	return out
}

// A FILE IS READ ABOUT, ALLOWED AND SENT BY ITS BYTES. Whoever answers reads which one it is
// and where to look at it, and the vendor gets it whole, in the form that the program wrote
// around it, and not before the yes.
//
// Mutation: leave its version off the card, and whoever answers looks at what the artifact
// holds by then. Or have the program hear its path for its name, and the vendor is told of
// the artifact's folders.
func TestAModulesFileIsSentAsItWasAllowed(t *testing.T) {
	t.Parallel()
	d := newPictureDesk(t)
	run := d.asks(t)
	card := d.card(t, run)
	const one = "\x89PNG one"
	want := growth.CardFile{Label: "Picture", Type: "image/png", Size: int64(len(one)), SHA256: string(objstore.HashOf([]byte(one))),
		Artifact: d.files.head.ID.String(), Path: "shots/phone-1.png", Version: d.files.head.HeadNumber}
	if card.Moved || !slices.Equal(card.Files, []growth.CardFile{want}) || len(card.Sends) != 1 || !strings.Contains(card.Sends[0].Body, want.SHA256) {
		t.Errorf("an administrator reads %+v, want the file %+v", card, want)
	}
	if d.vendor.count() != 0 {
		t.Fatalf("before the yes the desk was sent %+v", d.vendor.sent)
	}
	if res := d.allow(t, run); res.Failed {
		t.Fatalf("the agent reads %s", res.Output)
	}
	if got := d.vendor.last(t); d.vendor.count() != 1 || got.Request != "POST /api/tickets/12/files" || got.Company != "sk-1" ||
		got.Body != pictureForm("phone-1.png", "image/png")+one+"\r\n--b--\r\n" {
		t.Errorf("the desk got %+v", d.vendor.sent)
	}
	if steps := d.steps(); !slices.Equal(steps, []growth.Step{growth.StepAsked, growth.StepAllowed, growth.StepApplied}) {
		t.Errorf("the log has %v", steps)
	}
	for _, r := range d.log.growth {
		sent := func(c accessdomain.GrowthChange) bool {
			return c.Label == "Picture" && c.After == "sha256:"+want.SHA256
		}
		if err := r.Validate(); err != nil || r.HeldCall != run.HeldCall.ID || !slices.ContainsFunc(r.Changes, sent) {
			t.Errorf("the log would keep %+v: %v", r, err)
		}
	}
}

// SEVERAL FILES GO OUT IN THE ORDER THE AGENT NAMED THEM, each read about by itself, and all
// of them are what was allowed: once one has other bytes, none is sent.
//
// Mutation: send a file by the argument alone, and the vendor gets the first of a list for
// each of them.
func TestAModulesFilesAreSentInTheirOrder(t *testing.T) {
	t.Parallel()
	d := newPictureDesk(t)
	d.publishes(t, "PNG one", "PNG two", "PNG three")
	shot := func(n int) string {
		return strings.Replace(d.files.phoneShot(), "phone-1", fmt.Sprintf("phone-%d", n), 1)
	}
	d.args["more"] = shot(3) + ", " + shot(2) // One text for the list, as an agent may write it.
	run := d.asks(t)
	card := d.card(t, run)
	var read []string
	for _, f := range card.Files {
		read = append(read, f.Label+": "+f.Path)
	}
	if want := []string{"Picture: shots/phone-1.png", "More 1: shots/phone-3.png", "More 2: shots/phone-2.png"}; card.Moved || !slices.Equal(read, want) {
		t.Errorf("an administrator reads of the files %q, want %q (%+v)", read, want, card)
	}
	again := d.asks(t)
	if res := d.allow(t, run); res.Failed {
		t.Fatalf("the agent reads %s", res.Output)
	}
	form := func(name string) string { return pictureForm(name, "image/png") }
	if got := d.vendor.last(t); got.Body != form("phone-1.png")+"PNG one\r\n"+form("phone-3.png")+"PNG three\r\n"+form("phone-2.png")+"PNG two\r\n--b--\r\n" {
		t.Errorf("the desk got %q", got.Body)
	}
	d.publishes(t, "PNG one", "PNG two", "PNG four")
	if res := d.allow(t, again); !res.Failed || d.vendor.count() != 1 || !d.card(t, again).Moved {
		t.Errorf("with another third picture the desk got %+v, and the agent reads %s", d.vendor.sent, res.Output)
	}
}

// ANOTHER VERSION IS ANOTHER FILE, but for one with the same bytes. A yes to what is no
// longer there sends nothing, and the card says so before anybody gives it.
//
// Mutation: bind a yes to the file's name, and the vendor gets what nobody looked at.
func TestAModulesFileThatMovedIsNotSent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		between func(*testing.T, *pictureDesk)
		says    string // what the card notes
		sent    int
	}{
		"the same bytes again": {func(t *testing.T, d *pictureDesk) { d.publishes(t, "\x89PNG one") }, "", 1},
		"other bytes":          {func(t *testing.T, d *pictureDesk) { d.publishes(t, "\x89PNG two") }, "", 0},
		"no such file":         {func(_ *testing.T, d *pictureDesk) { d.files.version = artifactsdomain.Version{} }, `holds no file "shots/phone-1.png"`, 0},
		"in the trash":         {func(_ *testing.T, d *pictureDesk) { d.files.head.Status = artifactsdomain.StatusTrashed }, "is in the trash", 0},
	} {
		d := newPictureDesk(t)
		run := d.asks(t)
		c.between(t, d)
		card := d.card(t, run)
		if card.Moved != (c.sent == 0) || c.says != "" && (len(card.Findings) != 1 || !strings.HasPrefix(card.Findings[0], "This would be refused by now: ") ||
			!strings.Contains(card.Findings[0], c.says)) {
			t.Errorf("%s: an administrator reads %+v", name, card)
		}
		if res := d.allow(t, run); res.Failed != (c.sent == 0) || d.vendor.count() != c.sent {
			t.Errorf("%s: the desk was sent %+v, and the agent reads %s", name, d.vendor.sent, res.Output)
		}
	}
}

// A FILE GOES OUT FOR WHOEVER THE AGENT WORKS FOR, and nobody has an agent send what they
// may not open themselves: Ada's own artifact not for Bob, until it is shared with Bob.
//
// Mutation: file the module's tools without saying whom a turn works for, and no file is
// ever sent for anybody.
func TestAModulesFileIsHeldToWhoeverAskedForIt(t *testing.T) {
	t.Parallel()
	d := newPictureDesk(t)
	if err := d.fileModuleTools(t.Context(), d.Company()); err != nil {
		t.Fatal(err)
	}
	entry, _ := d.ToolsFor("ada").Lookup("desk_attach")
	attach := entry.Tool.(*builtin.ModuleTool)
	if _, refusal := attach.PrepareHold(t.Context(), d.turn("bob"), d.args); refusal == nil || tools.RefusalOf(*refusal) != tools.RefusalNotFound ||
		!strings.Contains(refusal.Output, "there is no artifact file") || !strings.HasSuffix(refusal.Output, "Nothing was sent.") {
		t.Errorf("for Bob, who may not open it, the agent reads %+v", refusal)
	}
	d.files.shareWith("bob")
	if _, refusal := attach.PrepareHold(t.Context(), d.turn("bob"), d.args); refusal != nil {
		t.Errorf("for Bob, whom it is shared with, the agent reads %s", refusal.Output)
	}
	if d.vendor.count() != 0 {
		t.Errorf("the desk was sent %+v", d.vendor.sent)
	}
}
