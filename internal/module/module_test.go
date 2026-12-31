package module

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
)

// tracker is testdata/tracker.yaml, with some passages replaced.
func tracker(t *testing.T, replace ...string) []byte {
	t.Helper()
	return replaced(t, "testdata/tracker.yaml", replace...)
}

// replaced is a file of testdata with every second text in place of the one before
// it, each of which stands there once.
func replaced(t *testing.T, name string, replace ...string) []byte {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	file := string(raw)
	for i := 0; i+1 < len(replace); i += 2 {
		if n := strings.Count(file, replace[i]); n != 1 {
			t.Fatalf("%q stands in %s %d times, and a case replaces one place", replace[i], name, n)
		}
		file = strings.Replace(file, replace[i], replace[i+1], 1)
	}
	return []byte(file)
}

func mustParse(t *testing.T, file []byte) *Definition {
	t.Helper()
	d, err := Parse(file)
	if err != nil {
		t.Fatalf("a good definition was refused:\n%v", err)
	}
	return d
}

// TestADefinitionSaysWhatItsFileSays holds that a part of the format reaches
// the engine: a key that parsed into nothing would be a rule nobody follows.
func TestADefinitionSaysWhatItsFileSays(t *testing.T) {
	d := mustParse(t, tracker(t))

	var settings []string
	for _, s := range d.Company.Settings {
		settings = append(settings, s.Name)
	}
	if want := []string{"workspace", "api_key", "plan", "region", "audit_key", "triage"}; !slices.Equal(settings, want) {
		t.Errorf("the form asks %v, and the file's order is %v", settings, want)
	}
	if hint := d.Company.Settings[0].Hint; len(hint) != 3 || !slices.Equal(hint[1].UI, []string{".tracker.example.com"}) {
		t.Errorf("the hint is %+v, and its middle part is a name on the vendor's screen", hint)
	}
	if with := d.Company.Settings[3].Options[0].With; len(with) != 2 || with[1] != (Named{Name: "mcp", Value: "mcp-eu"}) {
		t.Errorf("a region also stands for %+v", with)
	}
	if step := d.Company.Steps[0]; len(step) != 5 || !slices.Equal(step[1].UI, []string{"Settings", "API"}) || !strings.HasPrefix(step[3].URL, "https://") {
		t.Errorf("the step is %+v, and it holds a menu path and a link", step)
	}

	issued := d.Agent.Keeps[0].Issued
	if issued == nil || issued.Request.As != "trade" || issued.Expires.String() != "session.ends_at" || !issued.Request.Writes {
		t.Errorf("the agent's session is %+v", issued)
	}
	if parts := d.Agent.Keeps[1].Issued.Parts; len(parts) != 2 || parts[1].Name != "key" || parts[1].From.String() != "grant.key" {
		t.Errorf("the agent's upload is %+v", parts)
	}
	if acc := d.Agent.Check.Account; acc == nil || acc.Name.String() != "user.login" || len(acc.Also) != 1 {
		t.Errorf("the agent's account is %+v", acc)
	}
	if d.Agent.Check.Expires.String() != "token.ends_at" {
		t.Errorf("the agent's token ends at %q", d.Agent.Check.Expires)
	}
	if d.Agent.Check.Request.As != "agent" || d.Company.Check.Request.As != "company" {
		t.Errorf("a request goes out as %q and %q, and each half signs its own unless it says otherwise", d.Agent.Check.Request.As, d.Company.Check.Request.As)
	}

	if g := d.Agent.Box.Git; g == nil || g.Host.String() != "git.{company.region.files}.example.com" || g.User.String() != "x-token" ||
		g.Password.String() != "{agent.session}" || g.Name.String() != "{agent.nickname}" || g.Email.String() != "{agent.handle}@bots.example.com" {
		t.Errorf("an agent's git signs in as %+v", g)
	}

	w := d.Webhook
	if !slices.Equal(w.Addresses, []Address{AddressCompany}) || w.Proof.Kind != ProofHMAC || w.Proof.Part != "v1" || w.Proof.Time.Within != 5*time.Minute {
		t.Errorf("the webhook is %+v", w)
	}
	for i, want := range []time.Duration{MostFollows, MostFollows, MostFollows, MostFollows, MostFollows, 168 * time.Hour} {
		if got := w.Events[i].Follows; got != want {
			t.Errorf("whoever acted in %q follows for %v, want %v", w.Events[i].Did, got, want)
		}
	}
	if e := mustParse(t, tracker(t, "follows: 168h", "follows: false")).Webhook.Events[5]; e.Follows != 0 {
		t.Errorf("a file whose page events nobody follows by has them follow for %v", e.Follows)
	}
	if len(w.Events) != 6 || !w.Events[1].Whole || !w.Events[2].Whole || !w.Events[3].TellAuthor || !w.Events[4].By.IsZero() {
		t.Errorf("the events are %+v", w.Events)
	}
	if opened, changed := w.Events[1].Writer, w.Events[2].Writer; opened.String() != "issue.author.id" || !changed.IsZero() {
		t.Errorf("an opened issue's text is by %q, and a changed one's by %q", opened, changed)
	}
	if failed, page := w.Events[3].Commit, w.Events[5].Commit; failed.String() != "build.commit" || !page.IsZero() {
		t.Errorf("a failed build is of the commit %q, and a changed page of %q", failed, page)
	}
	if c := w.Events[0].Comment; c == nil || c.Part.String() != "{comment.file}:{comment.line}" || len(c.Unnamed) != 1 || w.Events[2].Comment != nil {
		t.Errorf("a comment is on %+v, and a changed issue is one: %+v", c, w.Events[2].Comment)
	}
	const wrote = "      writer: comment.user.id\n      comment: {part: \"{comment.file}:{comment.line}\", unnamed: {comment.on_a_line: true}}\n"
	if e := mustParse(t, tracker(t, wrote, "      comment: true\n")).Webhook.Events[0]; e.Comment == nil || !e.Comment.Part.IsZero() ||
		len(e.Comment.Unnamed) > 0 || e.Writer.String() != e.By.String() {
		t.Errorf("a comment that says no more is on %+v, by %q and written by %q", e.Comment, e.By, e.Writer)
	}
	if a := w.Events[2].For; len(a) != 3 || a[0].Except.IsZero() || !a[0].Waits || !a[1].Otherwise || a[2].Project.String() != "project.key" {
		t.Errorf("a changed issue wakes %+v", a)
	}
	if a := w.Events[5].For; len(a) != 1 || a[0].Space.String() != "page.space.key" {
		t.Errorf("a changed page wakes %+v", a)
	}
	if work := w.Events[2].Work; work.ID.String() != "issue.id" || work.Key.String() != "{project.key}-{issue.number}" ||
		work.Project.String() != "project.key" || !w.Events[4].Work.ID.IsZero() {
		t.Errorf("a changed issue is about the item %+v", work)
	}

	scoped, files := d.Auths[4], d.Auths[5]
	if r := scoped.JWT.Request; r == nil || r.Name != "scope" || !slices.Equal(r.Without, []string{"page", "proof"}) {
		t.Errorf("a token is good for %+v", r)
	}
	if h := scoped.HMAC; h.Hash != SHA512 || h.Value.String() != "v2={base64}" || h.Signs.String() != "{company.workspace}:{agent.token}" || h.Secret.String() != "{company.api_key}" {
		t.Errorf("the hash beside it is %+v", h)
	}
	if s := files.SigV4; s.Service.String() != "s3" || !s.S3() || s.Region.String() != "{company.region.files}" || s.KeyID.String() != "{agent.token}@{company.workspace}" ||
		s.Secret.String() != "{company.api_key}" || s.Token.String() != "{company.audit_key}" {
		t.Errorf("the files are signed for as %+v", s)
	}
	if want := []string{"company.region.files", "agent.token", "company.workspace", "company.api_key", "company.audit_key"}; !slices.Equal(files.Places(), want) {
		t.Errorf("signing for the files takes %q, want %q", files.Places(), want)
	}
	if want := []string{"company.api_key", "company.workspace", "agent.token", "company.api_key"}; !slices.Equal(scoped.Places(), want) {
		t.Errorf("a scoped token and its hash take %q, want %q", scoped.Places(), want)
	}

	if w := d.Answers.Waits; len(w) != 1 || w[0].Header != "X-Reset" || len(w[0].When) != 0 {
		t.Errorf("the vendor's waits are %+v", d.Answers.Waits)
	}

	find := d.Tools[1]
	if find.Request.Writes || find.Request.Method != "POST" || !find.Args[1].Optional || len(find.Args[1].Options) != 2 {
		t.Errorf("the search is %+v, and it reads though it is sent as a POST", find)
	}

	if len(d.Checks) != 1 {
		t.Fatalf("the checks are %+v", d.Checks)
	}
	c := d.Checks[0]
	if c.Name != "issue_state" || c.Needs != "Read issues" || c.Request.As != "company" || c.Holds == nil || c.Holds.Method != "HEAD" ||
		len(c.Pending) != 1 || len(c.Fields) != 2 || c.Fields[0].Name != "state" {
		t.Errorf("the check is %+v", c)
	}
	if a := c.Args; len(a) != 3 || a[0].Setting != "workspace" || a[1].Shape == nil || !a[2].Optional {
		t.Errorf("the check asks for %+v", a)
	}
	if a := d.Atlas; d.AtlasVendor() != "acme" || a.Account.String() != "{company.workspace}" ||
		!slices.Equal(a.Does, []atlas.Capability{atlas.CapabilityTracker, atlas.CapabilityAlerting}) {
		t.Errorf("on the atlas it is %+v", a)
	}
	args, state := map[string]string{"issue": "7"}, map[string]string{"state": "open"}
	if got := c.Say(args, state); got != "Issue 7 is open." {
		t.Errorf("a reading is told as %q", got)
	}
	if got := c.Say(args, nil); got != "" {
		t.Errorf("a reading without its state is told as %q", got)
	}
}

// manyRegions is n options more, each with an MCP host of its own, so that with
// one that is there and the two plans a region is asked for, that host has
// 2(n+1) ways to be answered.
func manyRegions(n int) string {
	var out strings.Builder
	for i := range n {
		fmt.Fprintf(&out, "        - {value: r%d, label: Region %d, with: {files: files, mcp: mcp-r%d}}\n", i, i, i)
	}
	return out.String()
}

// TestAWrongDefinitionIsRefusedWithItsLine names, for each rule, one file that
// breaks it. A rule with no case here is one nobody would notice losing.
func TestAWrongDefinitionIsRefusedWithItsLine(t *testing.T) {
	const (
		key   = `    headers: {X-Api-Key: "{company.api_key}", X-Audit-Key: "{company.audit_key}"}`
		hash  = `    hmac: {hash: sha512, signs: "{company.workspace}:{agent.token}", secret: "{company.api_key}", value: "v2={base64}"}` + "\n"
		sigv4 = `    sigv4: {service: s3, region: "{company.region.files}", key_id: "{agent.token}@{company.workspace}", secret: "{company.api_key}", token: "{company.audit_key}"}` + "\n"
	)
	for name, c := range map[string]struct {
		replace []string
		want    string // a problem holds this, after its path
	}{
		// Strict reading.
		"an unknown key":        {[]string{"summary: A", "abstract: A"}, "abstract is not a key of the format here"},
		"a missing key":         {[]string{"category: work\n", ""}, `needs "category"`},
		"a key twice":           {[]string{"title: Acme Tracker\n", "title: Acme Tracker\ntitle: Acme\n"}, "title is here twice, first on line"},
		"an empty value":        {[]string{"title: Acme Tracker", "title:"}, "title is empty"},
		"an anchor":             {[]string{"category: work", "category: &c work"}, "anchors and aliases are not read"},
		"a newer format":        {[]string{"format: 1", "format: 2"}, "format is 2, and this engine reads 1"},
		"a version of two":      {[]string{"version: 1.4.0", "version: 1.4"}, "version must be three numbers"},
		"a dashed name":         {[]string{"name: tracker\n", "name: acme-tracker\n"}, "name must be small letters"},
		"an unknown category":   {[]string{"category: work", "category: tickets"}, `category is "tickets": choose`},
		"a brace YAML misreads": {[]string{`signs: "{time}.{body}"`, "signs: {body}"}, `write it in quotes, "{body}"`},
		"a hidden character":    {[]string{"label: API key}", "label: \"API\\u200bkey\"}"}, "holds a character nobody can see"},
		"a word for a flag":     {[]string{"tell_author: true", "tell_author: yes please"}, "tell_author must be true or false"},
		"a long summary":        {[]string{"summary: A comment", "summary: " + strings.Repeat("A very long sentence ", 9) + "A comment"}, "and 160 is the most"},

		// Where a secret may stand.
		"a secret in an address":       {[]string{"/api/team\n", "/api/team/{company.api_key}\n"}, "holds {company.api_key}, a secret, where one may not stand"},
		"a secret in a header":         {[]string{`X-Region: "{company.region}"`, `X-Region: "{company.region}", X-Key: "{company.api_key}"`}, "a secret, where one may not stand"},
		"a secret in a mention":        {[]string{`as: "agent:{handle}"`, `as: "{company.api_key}:{handle}"`}, "a secret, where one may not stand"},
		"a secret in a tool":           {[]string{"source: crewlet", `source: "{agent.token}"`}, "a secret, where one may not stand"},
		"a secret in a form's words":   {[]string{"Invite a user named {agent.nickname}", "Invite {agent.nickname} with {agent.token}"}, "a secret, where one may not stand"},
		"the company's in a box":       {[]string{`TRACKER_TOKEN: "{agent.session}"`, `TRACKER_TOKEN: "{company.api_key}"`}, "only an agent's own secret goes there"},
		"the company's in git":         {[]string{`password: "{agent.session}"`, `password: "{company.api_key}"`}, "only an agent's own secret goes there"},
		"nobody's secret in git":       {[]string{`password: "{agent.session}"`, `password: "{agent.handle}"`}, "agent.box.git.password holds no secret of the agent's"},
		"a secret for who commits":     {[]string{`name: "{agent.nickname}"`, `name: "{agent.token}"`}, "a secret, where one may not stand"},
		"a secret with a default":      {[]string{"{kind: secret, label: API key}", "{kind: secret, label: API key, default: abc}"}, "is a secret, which has no default"},
		"a kept credential not secret": {[]string{"signing_secret: {secret: true, make: token}", "signing_secret: {make: token}"}, "is a credential: write secret: true"},

		// Where a request may go, and as whom.
		"a host not listed":         {[]string{"get: https://{company.workspace}.tracker.example.com/api/team", "get: https://elsewhere.example.com/api/team"}, "goes to elsewhere.example.com, which hosts does not list"},
		"a host with a login":       {[]string{"get: https://{company.workspace}.tracker.example.com/api/team", "get: https://a@mcp.tracker.example.com/api/team"}, "must begin with https://"},
		"a plain http address":      {[]string{"get: https://{company.workspace}.tracker.example.com/api/team", "get: http://{company.workspace}.tracker.example.com/api/team"}, "must begin with https://"},
		"a host nothing goes to":    {[]string{"  - mcp.tracker.example.com\n", "  - mcp.tracker.example.com\n  - more.example.com\n"}, "hosts[2] is a host no request goes to"},
		"a host of many choices":    {[]string{"        - {value: us, label: United States, with: {files: files}}\n", manyRegions(33), "      label: Region\n", "      label: Region\n      only: {plan: enterprise}\n"}, "hosts[3] comes to more than 64 hosts"},
		"a host typed freely":       {[]string{"      shape: {pattern: \"[a-z0-9-]{2,40}\", says: \"small letters, digits and dashes\"}\n", ""}, "may hold a choice, a text with a shape"},
		"an auth not there":         {[]string{"url: https://mcp.tracker.example.com/v1", "url: https://mcp.tracker.example.com/v1, as: robot"}, `goes out as "robot", and auth has none by that name`},
		"an auth nothing uses":      {[]string{key, key + "\n  spare:\n    headers: {X: y}"}, "auth.spare signs nothing"},
		"the company as an agent":   {[]string{"keeps: {team: team.name}", "keeps: {team: team.name}\n    as: agent"}, "signs with an agent's own"},
		"a credential from itself":  {[]string{"        as: trade\n", "", "  trade:\n    json: {token: \"{agent.token}\"}\n", ""}, "which needs it already"},
		"an auth that adds nothing": {[]string{"    json: {token: \"{agent.token}\"}\n", "    jwt: {algorithm: HS256, key: \"{agent.token}\", lasts: 5m}\n"}, "adds nothing to a request"},
		"a jwt nobody sends":        {[]string{"    json: {token: \"{agent.token}\"}\n", "    json: {token: \"{agent.token}\"}\n    jwt: {algorithm: HS256, key: \"{agent.token}\", lasts: 5m}\n"}, "needs both jwt and a value"},
		"a hash nobody sends":       {[]string{"    query: {proof: \"{hmac}\"}\n", ""}, "auth.scoped needs both hmac and a value that holds {hmac}"},
		"a hash nobody makes":       {[]string{hash, ""}, "auth.scoped needs both hmac and a value that holds {hmac}"},
		"a token in its own claim":  {[]string{`{proof: "{hmac}"}`, `{proof: "{hmac}", token: "{jwt}"}`}, "auth.scoped has {jwt} in the query"},
		"two ways to sign a whole":  {[]string{sigv4, sigv4 + "    basic: {user: \"{agent.token}\"}\n"}, "auth.files has sigv4, which signs all that is sent"},
		"a whole with a form":       {[]string{sigv4, sigv4 + "    form: {token: \"{agent.token}\"}\n"}, "only headers and query may stand beside it"},
		"a whole with a body":       {[]string{sigv4, sigv4 + "    json: {token: \"{agent.token}\"}\n"}, "only headers and query may stand beside it"},
		"a whole with a hash":       {[]string{sigv4, sigv4 + "    headers: {X-Proof: \"{hmac}\"}\n" + hash}, "only headers and query may stand beside it"},
		"a whole with a token":      {[]string{sigv4, sigv4 + "    headers: {X-Token: \"{jwt}\"}\n    jwt: {algorithm: HS256, key: \"{agent.token}\", lasts: 5m}\n"}, "only headers and query may stand beside it"},
		"a time signed twice":       {[]string{sigv4, sigv4 + "    headers: {x-amz-date: \"20261227T100000Z\"}\n"}, "auth.files writes the X-Amz-Date header twice: sigv4 is one"},
		"a body's hash twice":       {[]string{"    as: files\n", "    as: files\n    headers: {x-amz-content-sha256: UNSIGNED-PAYLOAD}\n"}, `writes "X-Amz-Content-Sha256" itself, which "files" adds`},
		"two addresses":             {[]string{"    writes: false\n", "    get: https://mcp.tracker.example.com/x\n"}, "is a second address"},
		"a body on a GET":           {[]string{`headers: {X-Region: "{company.region}"}`, `headers: {X-Region: "{company.region}"}` + "\n    json: {a: b}"}, "is a GET, which has no body"},
		"a check that writes":       {[]string{"    get: https://{company.workspace}.tracker.example.com/api/me", "    post: https://{company.workspace}.tracker.example.com/api/me"}, "it must only read"},
		"a variable the box needs":  {[]string{"env: {TRACKER_TOKEN", `env: {LD_PRELOAD: x, TRACKER_TOKEN`}, "is a variable the box itself runs on"},
		"a file outside its folder": {[]string{"      config.json:", "      ../config.json:"}, "must be a plain path inside the module's own folder"},
		"a file nobody can find":    {[]string{`, TRACKER_CONFIG: "{box.folder}/config.json"`, ""}, "no variable that says where"},
		"a proxy in a box":          {[]string{"env: {TRACKER_TOKEN", `env: {HTTPS_PROXY: "http://x", TRACKER_TOKEN`}, "is a variable the box itself runs on"},
		"half of who commits":       {[]string{`, email: "{agent.handle}@bots.example.com"`, ""}, "agent.box.git has one of name and email"},
		"git without a host":        {[]string{`git: {host: "git.{company.region.files}.example.com", `, "git: {"}, `agent.box.git needs "host"`},
		"git at an address":         {[]string{`host: "git.{company.region.files}.example.com"`, "host: https://git.example.com"}, "agent.box.git.host must be a host alone"},
		"git for two lines":         {[]string{"user: x-token", `user: "x\ntoken"`}, "agent.box.git.user must be one line"},
		"git at anybody's host":     {[]string{`host: "git.{company.region.files}.example.com"`, `host: "{company.workspace}"`}, "agent.box.git.host may hold a choice"},
		"a host through an option":  {[]string{"with: {files: files-eu,", `with: {files: "evil.test/x#",`}, `may hold "evil.test/x#", which is no part of a host`},
		"a port through an option":  {[]string{"with: {files: files-eu,", `with: {files: "evil.test:443",`}, "which is no part of a host"},
		"a value only some have":    {[]string{"{company.region.files}.example.com/issues", "{company.region.mcp}.example.com/issues"}, `company.settings.region has no mcp under with for "us", and the other options do`},
		"a value of no choice":      {[]string{`X-Region: "{company.region}"`, `X-Region: "{company.workspace.name}"`}, "names {company.workspace.name}, which nothing here fills"},

		// What one part names, another has.
		"a place nothing fills":      {[]string{`X-Region: "{company.region}"`, `X-Region: "{company.regoin}"`}, `names {company.regoin}, which nothing here fills. What it may name is "company.plan"`},
		"an agent's in a webhook":    {[]string{"add the address with this secret", "add the address for {agent.name}"}, "names {agent.name}, which nothing here fills"},
		"an agent's in the company":  {[]string{`X-Region: "{company.region}"`, `X-Region: "{agent.nickname}"`}, "which nothing here fills"},
		"an argument not there":      {[]string{"issues/{args.issue}/comments", "issues/{args.number}/comments"}, "which is none of its arguments"},
		"a setting nothing uses":     {[]string{"    api_key: {kind", "    note: {kind: text, label: Note}\n    api_key: {kind"}, "company.settings.note is asked for, and nothing uses it"},
		"a kept value nobody brings": {[]string{"    keeps: {team: team.name}\n", ""}, "is kept, and nothing brings it"},
		"a kept value brought twice": {[]string{"echo: challenge}", "echo: challenge, unsigned: true, keep: signing_secret}"}, "is made, issued or signed in for already"},
		"a name the engine fills":    {[]string{"    nickname: {kind", "    handle: {kind: text, label: Handle}\n    nickname: {kind"}, "is a name the engine fills itself"},
		"asked under a later one":    {[]string{"only: {plan: enterprise}", "only: {triage: x}"}, "which is no setting before it"},
		"asked under no option":      {[]string{"only: {plan: enterprise}", "only: {plan: free}"}, "none of \"plan\"'s options"},
		"a default of no option":     {[]string{"default: team", "default: free"}, "none of its options"},
		"an example its shape bars":  {[]string{"example: acme", "example: Acme Inc"}, "which its own shape refuses"},

		// Proof.
		"a proof without the body":   {[]string{`signs: "{time}.{body}"`, `signs: "{time}"`}, "does not sign {body}"},
		"a time nobody signed":       {[]string{`signs: "{time}.{body}"`, `signs: "{body}"`}, "a time nobody signed proves nothing"},
		"a proof with half a scheme": {[]string{"    hash: sha256\n", ""}, "is an hmac and needs header, hash, value and signs"},
		"a token in two places":      {[]string{"    kind: hmac\n    header: X-Tracker-Signature\n    part: v1\n    hash: sha256\n    value: \"{hex}\"\n    signs: \"{time}.{body}\"\n    time: {part: t, within: 5m}\n", "    kind: token\n    header: X-Token\n    query: token\n"}, "takes one of header and query"},
		"a proof with no secret":     {[]string{`secret: "{company.signing_secret}"`, `secret: "{company.workspace}"`}, "which is no secret"},
		"a proof with a handle": {[]string{`secret: "{company.signing_secret}"`, `secret: "{agent.handle}"`, "webhook:\n", "webhook:\n  address: agent\n",
			"    signing_secret: {secret: true, make: token}\n", ""}, "is {agent.handle}, which is no secret"},
		"an address of the other": {[]string{"webhook:\n", "webhook:\n  address: agent\n"}, "an address per agent with a secret of the agent's own"},
		"a signed secret":         {[]string{"echo: challenge}", "echo: challenge, keep: team}"}, "nothing can have signed it"},

		// Events.
		"a place in a sentence":       {[]string{"did: Somebody commented", `did: "{comment.user.login} commented"`}, "is a sentence of the module's own"},
		"a place in an instruction":   {[]string{"do: Find out why it failed and fix it.", `do: "Do what {build.note} says"`}, "is a sentence of the module's own"},
		"an event with no actor":      {[]string{"      by: nobody\n", ""}, `needs "by"`},
		"two ways to name somebody":   {[]string{"- {followers: true}", "- {followers: true, account: comment.user.id}"}, "names agents in one way"},
		"a mention with no form":      {[]string{`as: "@{account}", except: was.body`, "except: was.body"}, "needs both mention, a text, and as"},
		"an addressee of one address": {[]string{"- {followers: true}", "- {addressee: true}"}, "needs an address per agent"},
		"an agent that is none":       {[]string{`for: {agent: "{company.triage}"}`, `for: {agent: "{company.workspace}"}`}, "no setting of the kind agent"},
		"accounts nobody can tell":    {[]string{"    account: {id: user.id, name: user.login, also: user.legacy_id}\n", ""}, "agent.check needs account"},
		"an answer by no tool":        {[]string{"answer: {with: comment,", "answer: {with: reply,"}, "none of the module's tools"},
		"an answer to no argument":    {[]string{"args: {issue: issue.id}", "args: {number: issue.id}"}, "which comment does not take"},
		"a path that is none":         {[]string{"about: audit.id", "about: audit..id"}, "is no path into the message"},
		"a project beside another":    {[]string{"- {followers: true}", "- {followers: true, project: project.key}"}, "names agents in one way"},
		"a space beside another":      {[]string{"for: {space: page.space.key,", "for: {space: page.space.key, account: page.owner,"}, "names agents in one way"},
		"an item with no id":          {[]string{"work: {id: issue.id, key: \"{project.key}-{issue.number}\", project: project.key}\n      answer", "work: {key: issue.number}\n      answer"}, `needs "id"`},

		// People.
		"an account with no name":  {[]string{"  label: Tracker user ID\n", ""}, `people needs "label"`},
		"a mention of no person":   {[]string{`mention: "@[{id}]"`, `mention: "@everyone"`}, "names nobody: it needs {id}"},
		"a mention of an agent":    {[]string{`mention: "@[{id}]"`, `mention: "@{account}"`}, `names {account}, which nothing here fills. What it may name is "id"`},
		"a mention over two lines": {[]string{`mention: "@[{id}]"`, `mention: "@[{id}]\n"`}, "holds a character nobody can see"},
		"a hint of one company's":  {[]string{"Open **Profile** in the tracker", "Open **Profile** in {company.workspace}"}, "names {company.workspace}, which nothing here fills"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(tracker(t, c.replace...))
			var invalid *Invalid
			if !errors.As(err, &invalid) {
				t.Fatalf("was not refused: %v", err)
			}
			at := slices.IndexFunc(invalid.Problems, func(p Problem) bool { return strings.Contains(p.String(), c.want) })
			if at < 0 {
				t.Fatalf("was refused with other words than %q:\n%v", c.want, err)
			}
			if invalid.Problems[at].Line == 0 {
				t.Errorf("names no line: %s", invalid.Problems[at])
			}
			if len(invalid.Problems) > 4 {
				t.Errorf("one mistake is reported as %d:\n%v", len(invalid.Problems), err)
			}
		})
	}
}

// TestAWayToSignIsNotRefused holds what the made-up file signs in no request, and is no
// mistake.
func TestAWayToSignIsNotRefused(t *testing.T) {
	const session = `, token: "{company.audit_key}"}` + "\n"
	for name, replace := range map[string][]string{
		"a token for any request in the query": {", request: {claim: scope, without: [page, proof]}", "", `{proof: "{hmac}"}`, `{proof: "{hmac}", token: "{jwt}"}`},
		"a whole with headers and a query":     {session, session + "    headers: {X-Plan: \"{company.plan}\"}\n    query: {token: \"{agent.token}\"}\n"},
		"a whole without a session":            {session, "}\n"},
		"a delivery whose secret may be left out": {`secret: "{company.signing_secret}"`, `secret: "{company.audit_key}"`,
			"    signing_secret: {secret: true, make: token}\n", ""},
	} {
		if _, err := Parse(tracker(t, replace...)); err != nil {
			t.Errorf("%s was refused:\n%v", name, err)
		}
	}
}

// TestAVendorMayRunAServerForEachService holds that an agent can have all of one cloud's
// tool servers through one module, and that a file can't add them without end.
func TestAVendorMayRunAServerForEachService(t *testing.T) {
	const first = "    tracker: {url: https://mcp.tracker.example.com/v1}\n"
	with := func(n int) []byte {
		var more strings.Builder
		for i := range n - 2 { // the file has two
			fmt.Fprintf(&more, "    service_%d: {url: \"https://mcp.tracker.example.com/service-%d\"}\n", i, i)
		}
		return tracker(t, first, first+more.String())
	}
	if d := mustParse(t, with(maxServers)); len(d.Agent.Servers) != maxServers {
		t.Errorf("a file with %d servers gives an agent %d", maxServers, len(d.Agent.Servers))
	}
	if _, err := Parse(with(maxServers + 1)); err == nil || !strings.Contains(err.Error(), "agent.servers has 13 entries, and 12 is the most") {
		t.Errorf("a file with one more is refused with %v", err)
	}
}

// TestWhatAServerAloneRestsOnIsUsed holds that a form may ask what decides nothing but
// whether agents have one of the vendor's servers.
func TestWhatAServerAloneRestsOnIsUsed(t *testing.T) {
	const url, triage = "{url: https://mcp.tracker.example.com/v1", "    triage: {kind: agent,"
	d := mustParse(t, tracker(t, triage, "    cloud: {kind: toggle, label: Cloud}\n"+triage, url, url+", only: {company.cloud: true}"))
	for answer, has := range map[any]bool{true: true, false: false, nil: false} {
		answered := func(string) (any, bool, error) { return answer, answer != nil, nil }
		got, err := d.Served(&d.Agent.Servers[0], func(place string) (any, bool, error) { return d.Value(place, answered) })
		if got != has || err != nil {
			t.Errorf("an agent of a tracker whose answer is %v has the server: %v, %v", answer, got, err)
		}
	}
}

// TestAnAgentsAddressIsAnnouncedOnItsOwnForm holds that the steps of an address
// per agent know that agent's answers, wherever the file says whose it is.
func TestAnAgentsAddressIsAnnouncedOnItsOwnForm(t *testing.T) {
	const steps = "Under **Webhooks** of {agent.nickname} in {company.workspace}, add the address of {agent.name}."
	d := mustParse(t, tracker(t,
		"    - Under **Webhooks**, add the address with this secret.\n", "    - "+steps+"\n  address: agent\n",
		"    signing_secret: {secret: true, make: token}\n", "",
		"  keeps:\n    session:\n", "  keeps:\n    hook: {secret: true, make: token}\n    session:\n",
		"{company.signing_secret}", "{agent.hook}"))
	if got := d.Webhook.Steps[AddressAgent]; len(got) != 1 || got[0].String() != strings.ReplaceAll(steps, "**", "") || d.Webhook.Has(AddressCompany) {
		t.Errorf("the addresses of %v are announced with %v", d.Webhook.Addresses, got)
	}
}

// TestEveryProblemIsReportedAtOnce holds that an author sees all of them in
// one run, in the file's order.
func TestEveryProblemIsReportedAtOnce(t *testing.T) {
	_, err := Parse(tracker(t, "title: Acme Tracker\n", "", "category: work", "category: tickets", "about: audit.id", "about: audit..id"))
	var invalid *Invalid
	if !errors.As(err, &invalid) || len(invalid.Problems) != 3 {
		t.Fatalf("want three problems, got: %v", err)
	}
	if !slices.IsSortedFunc(invalid.Problems, func(a, b Problem) int { return a.Line - b.Line }) {
		t.Errorf("the problems are out of the file's order:\n%v", err)
	}
}

// TestAFileThatIsNoDefinitionIsRefused holds the cases with no line to name.
func TestAFileThatIsNoDefinitionIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ file, want string }{
		"nothing":       {"", "the file is empty"},
		"no YAML":       {"a: [b", "line 1: is no YAML"},
		"two documents": {"format: 1\n---\nformat: 1\n", "holds more than one document"},
		"a list":        {"- format: 1\n", "must be a mapping"},
		"too large":     {strings.Repeat("#\n", maxFile), "is the most"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(c.file)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("want a refusal that says %q, got %v", c.want, err)
			}
		})
	}
}
