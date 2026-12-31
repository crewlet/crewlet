package module

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// many is a flow mapping of n entries, each written by entry.
func many(n int, entry func(i int) string) string {
	var out []string
	for i := range n {
		out = append(out, entry(i))
	}
	return "{" + strings.Join(out, ", ") + "}"
}

// TestAValueOutOfItsFormIsRefused names one file for each way a value can be
// wrong in itself, where [TestAWrongDefinitionIsRefusedWithItsLine] has the
// rules that hold the parts to each other.
func TestAValueOutOfItsFormIsRefused(t *testing.T) {
	const (
		getTeam  = "    get: https://{company.workspace}.tracker.example.com/api/team\n"
		boxEnv   = `    env: {TRACKER_TOKEN: "{agent.session}", TRACKER_CONFIG: "{box.folder}/config.json"}`
		boxFile  = "      config.json: '{{\"token\": \"{agent.session}\", \"user\": \"{agent.handle}\"}}'\n"
		facts    = `      facts: {State: issue.state, Priority: 'issue.fields["Priority level"]'}` + "\n"
		notify   = "      notify: {about: Whether its followers are told, kind: toggle, optional: true}\n"
		nickname = "    nickname: {kind: text, label: Name in the tracker, optional: true}\n"
		issued   = "        expires: session.ends_at\n"
		parts    = "        parts: {id: grant.id, key: grant.key}\n"
		account  = "  account: \"{company.workspace}\"\n"
		apiKey   = "    api_key: {kind: secret, label: API key}\n"
		triage   = "    triage: {kind: agent, label: Who gets an issue nobody owns, optional: true}\n"
		site     = "    site: {kind: url, label: Site}\n"
		checks   = "\nchecks:\n"
		space    = "      space: {from: {setting: workspace}}\n"

		// secondCheck names the argument of the first, and means another list.
		secondCheck = "  zone_state:\n    about: A zone.\n    needs: Read zones\n    args: {space: {from: {setting: zone}}}\n" +
			"    get: https://mcp.tracker.example.com/{args.space}\n    fields: {state: state}\n"
		companyCheck = "  check:\n" + getTeam + "    headers: {X-Region: \"{company.region}\"}\n    keeps: {team: team.name}\n"
		deep         = "    json: {body: \"{args.body}\", options: {notify: \"{args.notify}\", source: crewlet}}\n"
	)
	nested := "x"
	for range maxDepth + 1 {
		nested = "{a: " + nested + "}"
	}
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"an end in words":         {[]string{"category: work\n", "category: work\nretires: {what: Tracker API v2, day: next spring}\n"}, "retires.day must be a day, written 2027-11-01"},
		"an end at an hour":       {[]string{"category: work\n", "category: work\nretires: {what: Tracker API v2, day: 2027-11-01T09:00:00Z}\n"}, "retires.day must be a day, written 2027-11-01"},
		"an end of nothing":       {[]string{"category: work\n", "category: work\nretires: {day: 2027-11-01}\n"}, `retires needs "what"`},
		"an end on no day":        {[]string{"category: work\n", "category: work\nretires: {what: Tracker API v2}\n"}, `retires needs "day"`},
		"a list for a word":       {[]string{"title: Acme Tracker", "title: [Acme Tracker]"}, "title must be one value"},
		"two lines for one":       {[]string{"title: Acme Tracker", `title: "Acme\nTracker"`}, "title must be one line"},
		"a word with a space":     {[]string{"title: Acme Tracker", `title: "Acme Tracker "`}, "title must not be empty, or begin or end with a space"},
		"Crewlet as its name":     {[]string{"title: Acme Tracker", "title: CREWLET"}, "title must be the vendor's name, and Crewlet is this engine's"},
		"a word for a list":       {[]string{"options:\n        - team\n        - {value: enterprise, label: Enterprise, note: Has audit events.}", "options: team"}, "options must be a list"},
		"an empty list":           {[]string{"steps:\n    - Under **Webhooks**, add the address with this secret.", "steps: []"}, "steps is an empty list"},
		"too long a list":         {[]string{"    - Under **Webhooks**, add the address with this secret.\n", strings.Repeat("    - Once more.\n", maxTodo+1)}, fmt.Sprintf("has %d items, and %d is the most", maxTodo+1, maxTodo)},
		"a key that is a list":    {[]string{"title: Acme Tracker\n", "title: Acme Tracker\n? [a, b]\n: c\n"}, "has a key that is not one word"},
		"a name in capitals":      {[]string{nickname, "    NickName: {kind: text, label: Name}\n"}, "must be named in small letters"},
		"too many names":          {[]string{"    team: {label: Team}\n", "    team: {label: Team}\n" + keeps(maxKeeps)}, fmt.Sprintf("and %d is the most", maxKeeps)},
		"a format in words":       {[]string{"format: 1", "format: one"}, "must be the format's number"},
		"a server in no words":    {server("{package: tracker-mcp}"), `needs "title"`},
		"a server by nothing":     {server("{title: Its own}"), "replaces[0] needs one of package"},
		"a server by both":        {server("{title: Its own, package: tracker-mcp, url: mcp.example.com}"), "replaces[0] needs one of package"},
		"a server with its scope": {server(`{title: Its own, package: "@acme/tracker-mcp"}`), "must be the package's name alone"},
		"a server with a pin":     {server("{title: Its own, package: tracker-mcp@1.2}"), "must be the package's name alone"},
		"a server with a scheme":  {server(`{title: Its own, url: "https://mcp.example.com/x"}`), "must be a host and the start of a path"},
		"a server with a query":   {server(`{title: Its own, url: "mcp.example.com/x?y=z"}`), "must be a host and the start of a path"},
		"a server at a port":      {server(`{title: Its own, url: "mcp.example.com:8443/x"}`), "must be a host and the start of a path"},
		"a server twice":          {server("{title: Its own, package: tracker-mcp}", "{title: Another, package: tracker-mcp}"), "replaces[1] is here twice"},
		"too many servers":        {server(slices.Repeat([]string{"{title: Its own, package: tracker-mcp}"}, maxReplaced+1)...), "and 8 is the most"},
		"no server":               {[]string{"title: Acme Tracker\n", "title: Acme Tracker\nreplaces: []\n"}, "replaces is an empty list"},
		"a host with a scheme":    {[]string{"  - mcp.tracker.example.com\n", "  - https://mcp.tracker.example.com\n"}, "must be a host alone"},
		"a host with a bad port":  {[]string{"  - mcp.tracker.example.com\n", "  - mcp.tracker.example.com:0\n"}, "must be a host alone"},
		"a host of one word":      {[]string{"  - mcp.tracker.example.com\n", "  - localhost\n"}, "must be a host alone"},
		"a value kept as a host":  {[]string{"  - mcp.tracker.example.com\n", "  - \"{company.team}.example.com\"\n"}, "names {company.team}, which is no setting"},
		"an empty address":        {[]string{getTeam, "    get: \"\"\n"}, "check.get is empty"},
		"too long an address":     {[]string{"/api/team\n", "/api/" + strings.Repeat("x", maxURL) + "\n"}, fmt.Sprintf("and %d is the most", maxURL)},
		"a bell in an address":    {[]string{getTeam, "    get: \"https://mcp.tracker.example.com/\\a\"\n"}, "check.get holds a character nobody can see"},
		"half a place":            {[]string{"/api/team\n", "/api/{team\n"}, "check.get "},
		"no address":              {[]string{getTeam, ""}, "needs an address under its method"},
		"two bodies":              {[]string{"    form: {q", "    json: {a: b}\n    form: {q"}, "has more than one body"},
		"a header with a space":   {[]string{"headers: {X-Region:", "headers: {X Region:"}, "is no name for a header or a field"},
		"too many fields":         {[]string{`form: {q: "{args.words}", state: "{args.state}"}`, "form: " + many(maxFields+1, func(i int) string { return fmt.Sprintf(`f%d: "{args.words}{args.state}"`, i) })}, fmt.Sprintf("has %d entries, and %d is the most", maxFields+1, maxFields)},
		"a body without a floor":  {[]string{deep, "    json: {body: \"{args.body}\", options: " + nested + "}\n"}, fmt.Sprintf("is more than %d levels deep", maxDepth)},
		"a number JSON lacks":     {[]string{"source: crewlet", "source: .inf"}, "is no JSON number"},
		"a number in hex":         {[]string{"source: crewlet", "source: 0x1F"}, "is no JSON number"},
		"an auth named nobody":    {[]string{"  trade:\n", "  nobody:\n"}, "is what a request without a credential goes out as"},
		"a time in words":         {[]string{"within: 5m", "within: soon"}, "must be a length of time such as"},
		"a time too short":        {[]string{"within: 5m", "within: 2s"}, "must be between 1m0s and 1h0m0s"},
		"a time from nowhere":     {[]string{"time: {part: t, within: 5m}", "time: {within: 5m}"}, "needs a header, or a part of the signature's own"},
		"the standard, explained": {[]string{"    kind: hmac\n", "    kind: standard\n"}, "is the standard scheme, which says everything but the secret"},
		"a signature of no place": {[]string{`value: "{hex}"`, "value: signed"}, "proof.value is not one signature"},
		"a signature twice":       {[]string{`value: "{hex}"`, `value: "{hex}{base64}"`}, "proof.value is not one signature"},
		"a hash twice":            {[]string{`"v2={base64}"`, `"{hex}{base64}"`}, "hmac.value is not one signature"},
		"a hash under no secret":  {[]string{`secret: "{company.api_key}", value`, `secret: "{company.workspace}", value`}, "hmac.secret is {company.workspace}, which is no secret"},
		"a hash under two":        {[]string{`secret: "{company.api_key}", value`, `secret: "{company.api_key}{agent.token}", value`}, "hmac.secret is not the place of one secret"},
		"a hash under a word":     {[]string{`secret: "{company.api_key}", value`, `secret: tracker, value`}, "hmac.secret is not the place of one secret"},
		"a hash rarely there":     {[]string{`secret: "{company.api_key}", value`, `secret: "{company.audit_key}", value`}, "names {company.audit_key}, which may have no value, where one is needed"},
		"a hash of what may lack": {[]string{`signs: "{company.workspace}:{agent.token}"`, `signs: "{company.audit_key}"`}, "names {company.audit_key}, which may have no value, where one is needed"},
		"a hash of nothing":       {[]string{`signs: "{company.workspace}:{agent.token}", `, ""}, `hmac needs "signs"`},
		"a hash of no kind":       {[]string{"{hash: sha512, ", "{"}, `hmac needs "hash"`},
		"a hash under nothing":    {[]string{`secret: "{company.api_key}", value`, "value"}, `hmac needs "secret"`},
		"a hash written nowhere":  {[]string{`, value: "v2={base64}"`, ""}, `hmac needs "value"`},
		"a claim of the engine's": {[]string{"{claim: scope,", "{claim: sub,"}, "scoped.jwt has sub say which request the token is for"},
		"a claim made twice":      {[]string{"lasts: 10m, request: {claim: scope", "lasts: 10m, claims: {scope: all}, request: {claim: scope"}, "scoped.jwt has scope under claims too"},
		"a claim without a name":  {[]string{"{claim: scope, without", "{without"}, `jwt.request needs "claim"`},
		"one left out twice":      {[]string{"[page, proof]", "[page, page]"}, "request.without[1] is here twice"},
		"a service in capitals":   {[]string{"{service: s3,", "{service: S3,"}, "sigv4.service is no name that a signature gives a service"},
		"a secret for a region":   {[]string{`region: "{company.region.files}"`, `region: "{company.api_key}"`}, "sigv4.region holds {company.api_key}, a secret, where one may not stand"},
		"a key that may lack":     {[]string{`key_id: "{agent.token}@{company.workspace}"`, `key_id: "{company.audit_key}"`}, "names {company.audit_key}, which may have no value, where one is needed"},
		"a whole under no secret": {[]string{`secret: "{company.api_key}", token`, `secret: "{company.workspace}", token`}, "sigv4.secret is {company.workspace}, which is no secret"},
		"a session among words":   {[]string{`token: "{company.audit_key}"`, `token: "s-{company.audit_key}"`}, "names {company.audit_key}, which may have no value, where one is needed"},
		"a whole without a key":   {[]string{`key_id: "{agent.token}@{company.workspace}", `, ""}, "sigv4 needs key_id and secret, or a certificate"},
		"a whole under nothing":   {[]string{`secret: "{company.api_key}", token`, "token"}, "sigv4 needs key_id and secret, or a certificate"},
		"a whole for nothing":     {[]string{"{service: s3, ", "{"}, `sigv4 needs "service"`},
		"a whole for nowhere":     {[]string{`region: "{company.region.files}", `, ""}, `sigv4 needs "region"`},
		"an echo without a name":  {[]string{"echo: challenge}", `echo: "{challenge}"}`}, "sends back an echo that has no name of its own"},
		"an echo of a list":       {[]string{"echo: challenge}", "echo: [challenge, token]}"}, "sends back an echo that has no name of its own"},
		"an echo in two ways":     {[]string{"echo: challenge}", "echo: challenge, header: X-Echo, text: true}"}, "sends its echo back in one way"},
		"an echo named and bare":  {[]string{"echo: challenge}", "echo: challenge, key: verification, text: true}"}, "sends its echo back in one way"},
		"words that may be empty": {[]string{`body: "{args.body}", options`, `body: "{args.body} {args.notify}", options`}, "names {args.notify}, which may have no value, where one is needed"},
		"a path that may be open": {[]string{"/api/search\n", "/api/search/{args.state}\n"}, "names {args.state}, which may have no value, where one is needed"},
		"a signer rarely asked":   {[]string{`X-Audit-Key: "{company.audit_key}"`, `X-Audit-Key: "Key {company.audit_key}"`}, "names {company.audit_key}, which may have no value, where one is needed"},
		"a toggle rarely asked":   {[]string{triage, "    loud: {kind: toggle, label: Loud, only: {plan: enterprise}}\n" + triage, "/api/team\n", "/api/team/{company.loud}\n"}, "names {company.loud}, which may have no value, where one is needed"},
		"a signer left out":       {[]string{"{kind: secret, label: Personal token}", "{kind: secret, label: Personal token, optional: true}", "    json: {token: \"{agent.token}\"}", "    json: {token: \"T{agent.token}\"}"}, "names {agent.token}, which may have no value, where one is needed"},
		"a list in an address":    {[]string{"issue: {about: The issue's id}, content:", "issue: {about: The issue's id, kind: list}, content:"}, "names {args.issue}, a list, where one value goes"},
		"a list in a header":      {[]string{"    form: {q", "    headers: {X-Words: \"{args.words}\"}\n    form: {q", "words: {about: What to look for}", "words: {about: What to look for, kind: list}"}, "names {args.words}, a list, where one value goes"},
		"a fragment":              {[]string{"/api/team\n", "/api/team#top\n"}, "has a #, and what follows one is never sent"},
		"a header not its own":    {[]string{"headers: {X-Region:", "headers: {host: example.com, X-Region:"}, "is a header the engine writes itself"},
		"two authorizations":      {[]string{`headers: {Authorization: "Bearer {agent.session}"}`, `{headers: {authorization: "Bearer {agent.session}"}, basic: {user: "{agent.session}"}}`}, "writes the Authorization header twice"},
		"a body for a GET":        {[]string{"/api/me\n", "/api/me\n    as: trade\n"}, `goes out as "trade", which adds to a request's body, and a GET has none`},
		"a body of another kind":  {[]string{"    as: files\n", "    as: trade\n"}, `goes out as "trade", which adds to another kind of body`},
		"a body for a server":     {[]string{"{url: https://mcp.tracker.example.com/v1}", "{url: https://mcp.tracker.example.com/v1, as: trade}"}, "what a tool server is sent is the engine's own"},
		"a name two write":        {[]string{"json: {minutes: 60}", "json: {minutes: 60, token: mine}"}, `writes "token" itself, which "trade" adds`},
		"a header two write":      {[]string{`headers: {X-Region:`, `headers: {x-api-key: mine, X-Region:`}, `writes "X-Api-Key" itself, which "company" adds`},
		"a proof of two secrets":  {[]string{`secret: "{company.signing_secret}"`, `secret: "{company.signing_secret}{company.api_key}"`}, "proof.secret is not the place of one secret"},

		// What the vendor answers.
		"a wait at any time":  {[]string{"  wait: X-Reset\n", "  wait: {header: X-Reset}\n"}, `needs "when"`},
		"a wait said nowhere": {[]string{"  wait: X-Reset\n", "  wait: {when: {header.X-Left: \"0\"}}\n"}, `needs "header"`},
		"a wait of its own":   {[]string{"  wait: X-Reset\n", "  wait: {header: X-Reset, for: 5}\n"}, "for is not a key of the format here"},

		// Settings.
		"a choice of nothing":       {[]string{"      options:\n        - {value: eu, label: Europe, with: {files: files-eu, mcp: mcp-eu}}\n        - {value: us, label: United States, with: {files: files}}\n", ""}, "is a choice and needs options"},
		"options of a text":         {[]string{nickname, "    nickname: {kind: text, label: Name, optional: true, options: [a, b]}\n"}, "has options, which only a choice has"},
		"units of a text":           {[]string{nickname, "    nickname: {kind: text, label: Name, units: project}\n"}, "has units, which only a list of the company's has"},
		"units of an agent's list":  {[]string{nickname, "    nickname: {kind: list, label: Names, units: project}\n"}, "has units, which only a list of the company's has"},
		"a word for no agent":       {[]string{nickname, "    nickname: {kind: text, label: Name, none: Nobody}\n"}, "has none, which only an agent has"},
		"nobody, or nothing":        {[]string{triage, "    triage: {kind: agent, label: Who, none: Nobody, optional: true}\n"}, "leave out optional and default"},
		"nobody, or somebody":       {[]string{triage, "    triage: {kind: agent, label: Who, none: Nobody, default: ada}\n"}, "leave out optional and default"},
		"a default left out":        {[]string{"      default: team\n", "      default: team\n      optional: true\n"}, "leave out optional"},
		"a shape of a toggle":       {[]string{nickname, "    nickname: {kind: toggle, label: Name, shape: {pattern: a, says: a}}\n"}, "has a shape, which a toggle has already"},
		"a default its shape bars":  {[]string{"      example: acme\n", "      default: Acme Inc\n"}, `has the default "Acme Inc", which its own shape refuses`},
		"a default without TLS":     {[]string{triage, triage + "    site: {kind: url, label: Site, default: \"http://api.example.com\"}\n"}, "must be an address such as https://api.example.com"},
		"a default of a page":       {[]string{triage, triage + "    site: {kind: url, label: Site, default: \"https://api.example.com/?a=b\"}\n"}, "must be an address such as https://api.example.com"},
		"a default of one word":     {[]string{triage, triage + "    site: {kind: url, label: Site, default: \"https://tracker/api\"}\n"}, "must be an address such as https://api.example.com"},
		"a pattern that is none":    {[]string{`pattern: "[a-z0-9-]{2,40}"`, `pattern: "[a-z"`}, "is no pattern"},
		"a person of no pattern":    {[]string{`pattern: "u-[a-z0-9]+"`, `pattern: "u-[a-z"`}, "people.shape.pattern is no pattern"},
		"asked under two others":    {[]string{"only: {plan: enterprise}", "only: {plan: enterprise, workspace: x}"}, "names one other setting and its answer"},
		"asked under a text":        {[]string{"only: {plan: enterprise}", "only: {workspace: acme}"}, "which is neither a choice nor a toggle"},
		"asked under half a toggle": {[]string{triage, "    loud: {kind: toggle, label: Loud}\n    triage: {kind: agent, label: Who, optional: true, only: {loud: maybe}}\n"}, "it is true or false"},
		"a server under a text":     {[]string{"{url: https://mcp.tracker.example.com/v1}", "{url: https://mcp.tracker.example.com/v1, only: {company.workspace: acme}}"}, `servers.tracker.only rests on "workspace", which is neither a choice nor a toggle`},
		"a server under no option":  {[]string{"{url: https://mcp.tracker.example.com/v1}", "{url: https://mcp.tracker.example.com/v1, only: {company.plan: free}}"}, `rests on an answer that is none of "plan"'s options`},
		"a server under nothing":    {[]string{"{url: https://mcp.tracker.example.com/v1}", "{url: https://mcp.tracker.example.com/v1, only: {plan: team}}"}, `rests on "plan", which is no setting: name one as company.<name> or agent.<name>`},
		"a server under what stays": {[]string{"{url: https://mcp.tracker.example.com/v1}", "{url: https://mcp.tracker.example.com/v1, only: {company.team: Core}}"}, `rests on "company.team", which is no setting`},
		"a server under two":        {[]string{"{url: https://mcp.tracker.example.com/v1}", "{url: https://mcp.tracker.example.com/v1, only: {company.plan: team, company.region: eu}}"}, "names one other setting and its answer"},
		"a server under no address": {[]string{nickname, "    nickname: {kind: url, label: Site, optional: true}\n", "{url: https://mcp.tracker.example.com/v1}", "{url: https://mcp.tracker.example.com/v1, only: {agent.nickname: tracker.example.com}}"}, `rests on "tracker.example.com", which is no address beginning with https:// or http://`},
		"a part of an address":      {[]string{triage, site + triage, "/api/team\n", "/api/team/{company.site.port}\n"}, "names {company.site.port}, which nothing here fills"},
		"a host's name for itself":  {[]string{triage, site + triage, "  - mcp.tracker.example.com\n", "  - \"{company.site.host}\"\n"}, "or one url setting alone"},
		"a hint of a host's name":   {[]string{triage, site + triage, "hint: The first part of your address, before **.tracker.example.com**.", `hint: "Open {company.site.host}."`}, "names {company.site.host}, which is no setting"},
		"a hint of a kept value":    {[]string{"hint: The first part of your address, before **.tracker.example.com**.", `hint: "You are {company.team}."`}, "names {company.team}, which is no setting"},
		"a hint with half a place":  {[]string{"hint: The first part of your address, before **.tracker.example.com**.", `hint: "Write { here."`}, "company.settings.workspace.hint "},

		// Kept values.
		"a value kept twice":          {[]string{"    team: {label: Team}\n", "    team: {label: Team}\n    region: {label: Region}\n"}, "is the name of a setting already"},
		"made and issued":             {[]string{"    session:\n      secret: true\n", "    session:\n      secret: true\n      make: token\n"}, "not both"},
		"a session without an end":    {[]string{issued, ""}, "needs one of expires"},
		"a session with two ends":     {[]string{issued, issued + "        lasts: 1h\n"}, "needs one of expires"},
		"a session of nothing":        {[]string{"        value: session.value\n", ""}, "needs one of value"},
		"a session of two kinds":      {[]string{parts, parts + "        value: grant\n"}, "needs one of value"},
		"parts that are none":         {[]string{parts, "        parts: {}\n"}, "needs one of value"},
		"too many parts":              {[]string{parts, "        parts: " + many(maxParts+1, func(i int) string { return fmt.Sprintf("p%d: a", i) }) + "\n"}, fmt.Sprintf("has %d entries, and %d is the most", maxParts+1, maxParts)},
		"several values as one":       {[]string{`X-Upload-Id: "{agent.upload.id}"`, `X-Upload-Id: "{agent.upload}"`}, "which is several values: name one, as {agent.upload.id}"},
		"a part it does not have":     {[]string{`X-Upload-Id: "{agent.upload.id}"`, `X-Upload-Id: "{agent.upload.name}"`}, `names {agent.upload.name}, which nothing here fills`},
		"a part of one value":         {[]string{`"Bearer {agent.session}"`, `"Bearer {agent.session.key}"`}, `names {agent.session.key}, which nothing here fills`},
		"a credential from its part":  {[]string{parts, parts + "        as: upload\n"}, `goes out as "upload", which needs it already`},
		"a credential through a part": {[]string{`    json: {token: "{agent.token}"}`, `    json: {token: "{agent.token}", key: "{agent.upload.key}"}`}, `agent.keeps.session is fetched by a request that goes out as "trade", which needs it already`},
		"a webhook's that ends":       {[]string{"webhook:\n", "webhook:\n  address: agent\n", `"{company.signing_secret}"`, `"{agent.upload.key}"`, "    signing_secret: {secret: true, make: token}\n", ""}, "which ends and is fetched again"},
		"kept and never read":         {[]string{"    team: {label: Team}\n", "    team: {}\n"}, "is kept, and nothing uses it"},
		"an answer kept nowhere":      {[]string{"keeps: {team: team.name}", "keeps: {team: team.name, plan_name: team.plan}"}, `fills "plan_name", which company.keeps does not have`},
		"a secret from a check":       {[]string{"    team: {label: Team}\n", "    team: {label: Team, secret: true}\n"}, `fills "team", a secret, from an answer`},
		"a secret kept in the open":   {[]string{"echo: challenge}", "echo: challenge, unsigned: true, keep: hook}", "    team: {label: Team}\n", "    team: {label: Team}\n    hook: {label: Hook}\n"}, `brings "hook", a secret: write secret: true`},
		"a value from two handshakes": {[]string{"  handshakes: {when: {type: ping}, echo: challenge}\n", "  handshakes:\n    - {when: {type: ping}, echo: a, unsigned: true, keep: hook}\n    - {when: {type: pong}, echo: a, unsigned: true, keep: hook}\n", "    team: {label: Team}\n", "    team: {label: Team}\n    hook: {label: Hook, secret: true}\n"}, "is brought by 2 things"},

		// A box, answers and conditions.
		"too many variables":           {[]string{boxEnv, `    env: {TRACKER_CONFIG: "{box.folder}", ` + many(maxBox, func(i int) string { return fmt.Sprintf(`V%d: "{agent.session}"`, i) })[1:]}, fmt.Sprintf("has %d entries, and %d is the most", maxBox+1, maxBox)},
		"too many files":               {[]string{"    files:\n" + boxFile, "    files: " + many(maxBox+1, func(i int) string { return fmt.Sprintf("f%d: x", i) }) + "\n"}, fmt.Sprintf("has %d entries, and %d is the most", maxBox+1, maxBox)},
		"a file that names its folder": {[]string{boxFile, "      config.json: '{box.folder}/key.pem'\n"}, "a file names its neighbour by a relative path"},
		"an answer that is any":        {[]string{"  says: error.message\n", "  says: error.message\n  down: {}\n"}, "fits every answer"},
		"a status that is none":        {[]string{"busy: [{status: 429}", "busy: [{status: 4xx}"}, `is "4xx", which is no HTTP status`},
		"too many tests":               {[]string{"when: {type: audit}", "when: " + many(maxTests+1, func(i int) string { return fmt.Sprintf("t%d: x", i) })}, fmt.Sprintf("has %d tests, and %d is the most", maxTests+1, maxTests)},
		"a test of no path":            {[]string{"when: {type: audit}", `when: {type: audit, "a..b": x}`}, "is no path into the message"},
		"a test of two kinds":          {[]string{"when: {type: audit}", "when: {type: {not: a, has: b}}"}, "takes one of not, has and present, and has 2"},
		"a test of no kind":            {[]string{"when: {type: audit}", "when: {type: {}}"}, "takes one of not, has and present, and has 0"},

		// Events and tools.
		"too many facts":            {[]string{facts, "      facts: " + many(maxFacts+1, func(i int) string { return fmt.Sprintf("F%d: a", i) }) + "\n"}, fmt.Sprintf("has %d entries, and %d is the most", maxFacts+1, maxFacts)},
		"a place without quotes":    {[]string{"for: build.started_by.id", "for: {build.started_by.id}"}, `for begins with a brace, which YAML reads as a mapping: write it in quotes, "{build.started_by.id}"`},
		"a key without its value":   {[]string{"for: build.started_by.id", "for: {followers}"}, "for.followers is empty"},
		"a writer of nothing":       {[]string{"      about: audit.id\n", "      about: audit.id\n      writer: audit.by\n"}, "of a text it does not have"},
		"a comment that is none":    {[]string{"      text: issue.body\n      whole: true\n", "      text: issue.body\n      comment: false\n"}, "comment must be true, or say what it is on"},
		"a comment that was edited": {[]string{"      text: issue.body\n      whole: true\n", "      text: issue.body\n      whole: true\n      comment: true\n"}, "is a comment: leave out chat"},
		"a comment on a commit":     {[]string{"      commit: build.commit\n", "      commit: build.commit\n      text: build.log\n      comment: true\n"}, "is a comment: leave out chat"},
		"a comment without words":   {[]string{"      text: comment.body\n      writer: comment.user.id\n", ""}, "is a comment, and it needs for, text"},
		"a comment by nobody":       {[]string{"      by: comment.user.id\n", "      by: nobody\n"}, "is a comment, and it needs for, text"},
		"who acted without a name":  {[]string{"{account: actor.id, name: actor.name}", "{account: actor.id}"}, `by needs "name"`},
		"a name of nobody's":        {[]string{"{account: actor.id, name: actor.name}", "{name: actor.name}"}, `by needs "account"`},
		"a comment on two parts":    {[]string{"{part: \"{comment.file}:{comment.line}\"", "{on: x, part: \"{comment.file}:{comment.line}\""}, "comment.on is not a key of the format here"},
		"a commit stated twice":     {[]string{"Branch: build.branch}", "commit: build.commit}"}, "has a fact Commit beside its commit"},
		"an author nobody named":    {[]string{"      by: nobody\n", "      by: nobody\n      tell_author: true\n"}, "tells its author, and says that nobody is named"},
		"a follow by nobody":        {[]string{"      by: nobody\n", "      by: nobody\n      follows: false\n"}, "follows goes with for, and with a by that is not nobody"},
		"a follow for ever":         {[]string{"follows: 168h", "follows: true"}, "must be false, or for how long whoever acted follows it"},
		"a follow of too long":      {[]string{"follows: 168h", "follows: 2161h"}, "must be between 1h0m0s and 2160h0m0s"},
		"a follow of a moment":      {[]string{"follows: 168h", "follows: 59m"}, "must be between 1h0m0s and 2160h0m0s"},
		"a follow nobody asks for":  {[]string{"- {followers: true}", "- {account: comment.user.id}"}, "and no event here has {followers: true}"},
		"otherwise than nothing":    {[]string{`for: {agent: "{company.triage}"}`, `for: {agent: "{company.triage}", otherwise: true}`}, "begins with an entry that counts only after another"},
		"a mention of nobody":       {[]string{`as: "agent:{handle}"`, `as: "agent:all"`}, "it needs {account}, {id} or {handle}"},
		"an exception of followers": {[]string{"- {followers: true}", "- {followers: true, except: was.body}"}, "which goes with account or mention"},
		"an exception of a project": {[]string{"because: It is in your unit's project, otherwise: true}\n      by: actor.id\n", "except: was.project, otherwise: true}\n      by: actor.id\n"}, "which goes with account or mention"},
		"a value that is no text":   {[]string{"about: audit.id", `about: "{audit.id"`}, "webhook.events[4].about "},
		"a value of no path":        {[]string{"about: audit.id", `about: "{audit..id}"`}, "has {audit..id}, which is no path into the message"},
		"a tool of too long a name": {[]string{"\nname: tracker\n", "\nname: " + strings.Repeat("a", MaxName) + "\n"}, "is " + strings.Repeat("a", MaxName) + "_"},
		// Checks.
		"a check about anybody":          {[]string{space, ""}, "names {args.space}, which is none of its arguments"},
		"a check nobody bound":           {[]string{"{from: {setting: workspace}}", `{shape: {pattern: "[a-z]+", says: a space}}`}, "asks about nothing the company named"},
		"a check bound at will":          {[]string{"{from: {setting: workspace}}", "{from: {setting: workspace}, optional: true}", "/spaces/{args.space}/issues/{args.issue}\n    query: {", "/issues/{args.issue}\n    query: {space: \"{args.space}\", "}, "asks about nothing the company named"},
		"a check of a lost argument":     {[]string{"/spaces/{args.space}/", "/spaces/"}, "space is asked for, and the request does not use it"},
		"an argument held to none":       {[]string{"{from: {setting: workspace}}", "{}"}, "needs one of from, where the company named what it may be, and shape"},
		"an argument held to both":       {[]string{"{from: {setting: workspace}}", "{from: {setting: workspace}, shape: {pattern: a, says: a}}"}, "needs one of from, where the company named what it may be, and shape"},
		"a check of no setting":          {[]string{"{from: {setting: workspace}}", "{from: {setting: team}}"}, `is one of "team", which is none of the company's settings`},
		"a check of a secret":            {[]string{"{from: {setting: workspace}}", "{from: {setting: api_key}}"}, `is one of "api_key", a secret`},
		"one name, two lists":            {[]string{checks, checks + secondCheck}, "is one of workspace here, and one of zone in another check"},
		"a check that writes":            {[]string{"    get: https://{company.workspace}.tracker.example.com/api/spaces/", "    post: https://{company.workspace}.tracker.example.com/api/spaces/"}, "is made again and again, so it must only read"},
		"a check asked by a write":       {[]string{"holds:\n      head: ", "holds:\n      post: "}, "only asks whether the check can be made"},
		"a check as an agent":            {[]string{"    pending: {issue.state", "    as: agent\n    pending: {issue.state"}, `goes out as "agent", which signs with an agent's own`},
		"a sentence that comes and goes": {[]string{"is {state}.", "on {args.branch} is {state}."}, "names {args.branch}, which nothing here fills"},
		"a sentence of the company":      {[]string{"is {state}.", "is {state} at {company.workspace}."}, "names {company.workspace}, which nothing here fills"},
		"a check nothing allows":         {[]string{companyCheck, "", "    team: {label: Team}\n", "", "    holds:\n      head: https://{company.workspace}.tracker.example.com/api/issues\n", ""}, "needs holds, a request that says whether the credential may make it"},
		"somebody else's word":           {[]string{"vendor: acme\n", "vendor: gitlet\n"}, "none of the atlas's own"},
		"a vendor in capitals":           {[]string{"vendor: acme\n", "vendor: Acme\n"}, "must be small letters, digits and single underscores"},
		"an account that is a secret":    {[]string{account, "  account: \"{company.api_key}\"\n"}, "holds {company.api_key}, a secret"},
		"an account of an answer":        {[]string{account, "  account: \"{company.team}\"\n"}, "names {company.team}, which the vendor's answer brings"},
		"an account nobody gave":         {[]string{account, "  account: \"{company.spcae}\"\n"}, "names {company.spcae}, which nothing here fills"},
		"what no vendor does":            {[]string{"[tracker, alerting]", "[tracker, cooking]"}, "is \"cooking\": choose"},
		"one thing done twice":           {[]string{"[tracker, alerting]", "[tracker, tracker]"}, "is here twice"},
		"a module named as the atlas is": {[]string{"name: tracker\n", "name: ssh\n", "  vendor: acme\n", ""}, "say whose account it is, as atlas.vendor"},
		"options of a toggle":            {[]string{notify, "      notify: {about: Whether, kind: toggle, optional: true, options: [a]}\n"}, "has options, which only a text has"},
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
		})
	}
}

// server gives the file the vendor's own servers it stands in the place of.
func server(entries ...string) []string {
	return []string{"title: Acme Tracker\n", "title: Acme Tracker\nreplaces:\n  - " + strings.Join(entries, "\n  - ") + "\n"}
}

// keeps is n more kept values.
func keeps(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "    kept%d: {label: Kept}\n", i)
	}
	return b.String()
}
