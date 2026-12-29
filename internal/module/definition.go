package module

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Format is the version of the format this build reads.
const Format = 1

// ConnectionName is what people read for a connection to of, whose title is title:
// that alone, with the connection's own name beside it where its owner gave it another,
// as for a second account at one app.
func ConnectionName(title string, of Ref, connection string) string {
	if connection == of.Own() {
		return title
	}
	return title + " (" + connection + ")"
}

// Definition is a module's `module.yaml`, read and checked whole.
type Definition struct {
	// Name is the module's own, the same as its key under `integrations:`
	// unless the company document says otherwise.
	Name    string
	Version string

	// Title is how a person names the app, and Summary one sentence on what
	// connecting it does.
	Title    string
	Summary  string
	Category Category

	// Hosts are the only hosts the engine sends this module's requests to.
	Hosts []Host

	Company Party
	Agent   *Agent

	// People is how the vendor knows the company's people, nil for a module that
	// has no use for it.
	People *People

	Auths   []Auth
	Answers Answers
	Webhook *Webhook
	Tools   []Tool
	Checks  []Probe
	Atlas   Atlas

	// Pages are the vendor's own pages a person can be shown the way to. The
	// first is the one shown where another can't be.
	Pages []Page

	// Jobs are the parts of the engine that the app is asked by.
	Jobs Jobs

	// Spend is what the company limits before a tool may spend, nil for a module that
	// spends nothing.
	Spend *Spend

	// Retires is what this version calls that the vendor takes away on a day.
	Retires []Retirement

	// Replaces are the vendor's own MCP servers that no agent may have beside this.
	Replaces []Replaced

	// Program is nil for a module that is its definition alone.
	Program *Program

	// Products are what the module connects beside its own, each a definition with a
	// connection of its own, and Base is the module's for one of them, nil for itself.
	Products []*Definition
	Base     *Definition
}

// Category is where the Integrations page lists a module.
type Category string

// The kinds of app the page has a heading for.
const (
	CategoryChat        Category = "chat"
	CategoryWork        Category = "work"
	CategoryDocs        Category = "docs"
	CategoryCode        Category = "code"
	CategoryAlerts      Category = "alerts"
	CategoryCloud       Category = "cloud"
	CategoryMobile      Category = "mobile"
	CategoryDesign      Category = "design"
	CategorySupport     Category = "support"
	CategorySales       Category = "sales"
	CategoryPayments    Category = "payments"
	CategoryAdvertising Category = "advertising"
	CategoryAnalytics   Category = "analytics"
	CategoryAdRevenue   Category = "ad_revenue"
	CategoryOther       Category = "other"
)

// Categories is every one, in the order the page shows them. The set is
// closed: a category of an author's own would be a heading over one card.
var Categories = []Category{
	CategoryChat, CategoryWork, CategoryDocs, CategoryCode, CategoryAlerts, CategoryCloud, CategoryMobile,
	CategoryDesign, CategorySupport, CategorySales, CategoryPayments, CategoryAdvertising, CategoryAnalytics,
	CategoryAdRevenue, CategoryOther,
}

// Valid reports whether c is one this build knows.
func (c Category) Valid() bool { return slices.Contains(Categories, c) }

const (
	// maxFile bounds the file. The longest of today's integrations, written
	// in this format, is under 20 KB.
	maxFile    = 256 << 10
	maxHosts   = 32
	maxAuths   = 12
	maxTitle   = 40
	maxSummary = 160
)

// Parse reads a definition. It refuses one with anything wrong in it, with an
// [Invalid] that names every problem.
func Parse(file []byte) (*Definition, error) { return ParseAll(file, nil) }

// open is file as YAML, for one reader to read.
func open(file []byte) (*reader, error) {
	if len(file) > maxFile {
		return nil, whole("is %d KB, and %d KB is the most", len(file)>>10, maxFile>>10)
	}
	dec := yaml.NewDecoder(bytes.NewReader(file))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, whole("the file is empty")
		}
		return nil, &Invalid{Problems: []Problem{noYAML(file, err)}}
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, whole("holds more than one document")
	}
	r := &reader{named: map[string]at{}}
	root := at{r: r, node: doc.Content[0]}
	r.root = root
	// Before anything else, since both make a short file stand for a long
	// one, and a value for one written elsewhere.
	if line := aliased(root.node); line > 0 {
		return nil, &Invalid{Problems: []Problem{{Line: line, Message: "anchors and aliases are not read: write the value where it stands"}}}
	}
	return r, nil
}

// refusal is everything the readers found wrong, each file's in its own order, and nil
// for nothing.
func refusal(all []*reader) error {
	var out []Problem
	for _, r := range all {
		slices.SortStableFunc(r.problems, func(a, b Problem) int { return a.Line - b.Line })
		out = append(out, r.problems...)
	}
	if len(out) == 0 {
		return nil
	}
	return &Invalid{Problems: out}
}

func (a at) definition() *Definition {
	d := &Definition{}
	known := a.parts(d)
	maps.Copy(known, keys{
		"format": func(v at) {
			s, ok := v.scalar()
			switch n, err := strconv.Atoi(s); {
			case !ok:
			case err != nil || n < 1:
				v.fail("must be the format's number, %d", Format)
			case n != Format:
				v.fail("is %d, and this engine reads %d: a newer engine reads a newer format", n, Format)
			}
		},
		"name": func(v at) {
			if d.Name = v.phrase(MaxName); d.Name != "" && !IsName(d.Name) {
				v.fail("must be small letters, digits and single underscores, beginning with a letter")
			}
		},
		"version": func(v at) {
			if d.Version = v.phrase(MaxName); d.Version != "" && !isVersion(d.Version) {
				v.fail("must be three numbers such as 1.4.0")
			}
		},
		"products": func(v at) { v.productNames() },
	})
	a.object(known, "format", "name", "version", "title", "summary", "category")
	return d
}

// parts are the keys of d that a module's file and a product's both have.
func (a at) parts(d *Definition) keys {
	return keys{
		"title": func(v at) {
			// EVERY STEP AT THE VENDOR IS PLACED BY THIS TITLE, so it can't be the
			// name of the place that every step in Crewlet names.
			if d.Title = v.phrase(maxTitle); strings.EqualFold(d.Title, "Crewlet") {
				v.fail("must be the vendor's name, and Crewlet is this engine's")
			}
		},
		"summary":  func(v at) { d.Summary = v.phrase(maxSummary) },
		"category": func(v at) { d.Category = oneOf(v, Categories) },
		"hosts": func(v at) {
			v.r.hostsSaid = true
			v.list(maxHosts, func(v at) {
				h := v.hostEntry()
				if h.IsZero() {
					v.r.hostRefused = true
					return
				}
				d.Hosts = append(d.Hosts, h)
				v.r.hosts = append(v.r.hosts, v)
			})
		},
		"company": func(v at) { v.object(v.partyKeys(&d.Company, companyHalf)) },
		"agent":   func(v at) { d.Agent = v.agent() },
		"people":  func(v at) { d.People = v.people() },
		"auth": func(v at) {
			v.named(maxAuths, func(name string, v at) { d.Auths = append(d.Auths, v.auth(name)); v.r.auths = append(v.r.auths, v) })
		},
		"atlas":   func(v at) { d.Atlas = v.atlas() },
		"answers": func(v at) { d.Answers = v.answers() },
		"webhook": func(v at) { d.Webhook = v.webhook() },
		"program": func(v at) { d.Program = v.program() },
		"tools": func(v at) {
			v.named(maxTools, func(name string, v at) { d.Tools = append(d.Tools, v.tool(name)); v.r.tools = append(v.r.tools, v) })
		},
		"checks": func(v at) {
			v.named(maxProbes, func(name string, v at) { d.Checks = append(d.Checks, v.probe(name)) })
		},
		"pages": func(v at) {
			v.named(maxPages, func(name string, v at) { d.Pages = append(d.Pages, v.page(name)) })
		},
		"jobs":     func(v at) { d.Jobs = v.jobs() },
		"spend":    func(v at) { d.Spend = v.spend() },
		"replaces": func(v at) { d.Replaces = v.replaces() },
		"retires": func(v at) {
			v.oneOrMore(maxRetires, func(v at) { d.Retires = append(d.Retires, v.retirement()) })
		},
	}
}

func whole(format string, args ...any) error {
	var r reader
	at{r: &r, node: &yaml.Node{}}.fail(format, args...)
	return &Invalid{Problems: r.problems}
}

// aliased is the line of the first anchor or alias under n, and zero for none.
func aliased(n *yaml.Node) int {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return n.Line
	}
	for _, c := range n.Content {
		if line := aliased(c); line > 0 {
			return line
		}
	}
	return 0
}

// isVersion reports a release's version: three numbers, and a suffix after a
// dash for one that is not final.
func isVersion(s string) bool {
	core, suffix, dashed := strings.Cut(s, "-")
	if dashed && (suffix == "" || strings.ContainsFunc(suffix, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-'
	})) {
		return false
	}
	numbers := strings.Split(core, ".")
	return len(numbers) == 3 && !slices.ContainsFunc(numbers, func(n string) bool {
		v, err := strconv.ParseUint(n, 10, 31)
		return err != nil || strconv.FormatUint(v, 10) != n
	})
}

// host is a host as a definition names one, and nothing where it is refused.
func (a at) host() Template { return a.hostIn(nil) }

// hostIn is a host whose own places are parts of its name that the file says more of.
func (a at) hostIn(own []string) Template {
	h := a.template(maxLabel*4, spot{half: companyHalf, host: true, optional: true, own: own})
	if !h.IsZero() && !isHost(h) {
		a.fail("must be a host alone, such as api.example.com or \"{company.region}.example.com\", or one url setting%s", moreThanHost(h.String()))
		return Template{}
	}
	return h
}

// moreThanHost is what to change in an entry that is no host for a reason an author can
// be told, and empty for any other.
func moreThanHost(s string) string {
	switch scheme, rest, address := strings.Cut(s, "://"); {
	case address && hostIn(rest) == rest:
		return ": leave out " + scheme + "://"
	case strings.Contains(s, "*"):
		return ": there is no wildcard, so list each host"
	case hostIn(s) != s:
		return ": leave out all but the name"
	}
	return ""
}

// isHost reports a host as a definition lists one: labels and dots, with a
// port where it needs one, and a place for each part that is a setting.
func isHost(t Template) bool {
	if _, only := t.Only(); only {
		return true
	}
	plain := t.String()
	for _, place := range t.Places() {
		plain = strings.Replace(plain, "{"+place+"}", "x", 1)
	}
	return isHostName(plain)
}

// isHostName reports a host written out, with a port where it needs one.
func isHostName(s string) bool {
	name, port, ported := strings.Cut(s, ":")
	if ported {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	if !strings.Contains(name, ".") {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || label[0] == '-' || label[len(label)-1] == '-' || strings.ContainsFunc(label, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
		}) {
			return false
		}
	}
	return true
}
