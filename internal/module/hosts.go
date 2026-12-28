package module

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Host is one entry of [Definition.Hosts]. Most are a name with the company's answers in it.
//
// A PROGRAM MAY CHOOSE A LABEL OF ONE where the file says what may stand there: a cloud has
// a host for each region, and which of them an account uses is the vendor's to say. Whoever
// installs the module is shown the host with the label in it, so what a label may be is
// never open, and the end of the name is never one.
type Host struct {
	Template
	Where []Label
}

// Label is one part between two dots of a host's name, or a word of an [Auth].
type Label struct {
	Name string

	// OneOf are the words it may be, or Pattern what one looks like, held whole.
	OneOf   []string
	Pattern *regexp.Regexp
}

// service is where the service of a signature is a label of the host, by its name.
type service struct {
	at    at
	label string
}

const (
	maxLabels      = 3
	maxLabelValues = 24
)

// hostLabel is the scope of what stood at a label of the host a request goes to
// (`host.region`), which its signature may have to name.
const hostLabel = "host"

// takes reports whether value may stand at l.
func (l Label) takes(value string) bool {
	if l.Pattern != nil {
		return l.Pattern.MatchString(value)
	}
	return slices.Contains(l.OneOf, value)
}

// Label is the one a place of h's name stands for, and nil for an answer of the company's.
func (h Host) Label(place string) *Label {
	if i := slices.IndexFunc(h.Where, func(l Label) bool { return l.Name == place }); i >= 0 {
		return &h.Where[i]
	}
	return nil
}

// at reports whether u is there, with what stands at each label. given says that a person
// of the company gave the address.
func (h Host) at(u *url.URL, values Values) (labels map[string]string, is, given bool, err error) {
	filled := func(place string) (any, bool, error) {
		if h.Label(place) != nil {
			return "x", true, nil
		}
		return values(place)
	}
	address, given, err := h.Base(filled)
	if err != nil {
		return nil, false, false, err
	}
	if len(h.Where) == 0 {
		at, bad := url.Parse(address)
		return nil, bad == nil && originOf(at) == originOf(u), given, nil
	}
	var name strings.Builder
	for _, p := range h.parts {
		switch {
		case p.place == "":
			name.WriteString(regexp.QuoteMeta(p.words))
		case h.Label(p.place) != nil:
			name.WriteString("([a-z0-9-]+)")
		default:
			v, bad := values.text(p.place)
			if bad != nil {
				return nil, false, false, bad
			}
			name.WriteString(regexp.QuoteMeta(strings.ToLower(v)))
		}
	}
	whole, err := regexp.Compile(`\A` + name.String() + `\z`)
	if err != nil {
		return nil, false, false, err
	}
	to := originOf(u)
	found := whole.FindStringSubmatch(to.host)
	if to.scheme != "https" || found == nil {
		return nil, false, false, nil
	}
	labels = map[string]string{}
	for _, place := range h.Places() {
		if l := h.Label(place); l != nil {
			if labels[place] = found[len(labels)+1]; !l.takes(labels[place]) {
				return nil, false, false, nil
			}
		}
	}
	return labels, true, false, nil
}

// hostEntry reads an entry of the definition's hosts: a name, or one with labels that a
// program chooses.
func (a at) hostEntry() Host {
	if !a.isMapping() {
		return Host{Template: a.host()}
	}
	var h Host
	var name *at
	seen := a.object(keys{
		"host": func(v at) { name = &v },
		"where": func(v at) {
			v.named(maxLabels, func(name string, v at) {
				if l := v.label(name, true); l.Pattern != nil || len(l.OneOf) > 0 {
					h.Where = append(h.Where, l)
					if v.r.labels == nil {
						v.r.labels = map[string]bool{}
					}
					v.r.labels[name] = true
				}
			})
		},
	}, "host", "where")
	if !seen["host"] || len(h.Where) == 0 {
		return Host{}
	}
	var own []string
	for _, l := range h.Where {
		own = append(own, l.Name)
	}
	if h.Template = name.hostIn(own); h.IsZero() {
		return Host{}
	}
	labels := strings.Split(h.text, ".")
	for _, l := range h.Where {
		if n := strings.Count(h.text, "{"+l.Name+"}"); n != 1 || !slices.Contains(labels, "{"+l.Name+"}") {
			name.fail("must have {%s} once, as all that stands between two dots of the name", l.Name)
			return Host{}
		}
	}
	return h
}

// label is what a program may choose for name: one of a list, or what a pattern holds
// whole. inHost says that it stands between two dots of a host's name.
func (a at) label(name string, inHost bool) Label {
	l := Label{Name: name}
	if a.node.Kind != yaml.SequenceNode {
		if p := a.phrase(maxPattern); p != "" {
			re, err := regexp.Compile(`\A(?:` + p + `)\z`)
			if err != nil {
				a.fail("is no pattern: %s", err)
				return Label{}
			}
			l.Pattern = re
		}
		return l
	}
	a.list(maxLabelValues, func(v at) {
		switch word := v.phrase(63); {
		case word == "":
		case inHost && !isHostName(word+".example") || strings.Contains(word, "."):
			v.fail("is no part between two dots of a host's name: small letters, digits and dashes")
		default:
			l.OneOf = append(l.OneOf, word)
		}
	})
	return l
}

// settleLabels holds the end of each host's name to the file, so that a label never stands
// for a name anybody could register: two parts at least follow the last one.
//
// A label that names the service of a signature is one of a list, none of it s3: that is
// signed another way, by an auth of its own.
func (r *reader) settleLabels(d *Definition) {
	for _, s := range r.services {
		for _, h := range d.Hosts {
			if l := h.Label(s.label); l != nil && (l.Pattern != nil || slices.Contains(l.OneOf, "s3")) {
				s.at.fail("is what stands at {%s} in %s: a service is one of a list, without s3, which is signed another way", s.label, h)
			}
		}
	}
	for i, h := range d.Hosts {
		if len(h.Where) == 0 {
			continue
		}
		dots := 0
		for _, p := range h.parts {
			switch s, _ := d.Find(p.place); {
			case p.place == "":
				dots += strings.Count(p.words, ".")
			case h.Label(p.place) != nil:
				dots = 0
			case s != nil && s.Kind == SettingChoice:
				dots += s.fewestDots(p.place)
			}
		}
		if dots < 2 {
			r.hosts[i].fail("may end in a name that is anybody's: at least two parts follow the last one that a program chooses, " +
				"as in {region}.cloud.example")
		}
	}
}

// fewestDots is how many dots there are at least in what the choice puts at place.
func (s *Setting) fewestDots(place string) int {
	fewest := -1
	for _, o := range s.Options {
		value := o.Value
		if further, ok := strings.CutPrefix(place, valuePlace(place)+"."); ok {
			if value, ok = o.with(further); !ok {
				continue // the host is not there with this answer
			}
		}
		if n := strings.Count(value, "."); fewest < 0 || n < fewest {
			fewest = n
		}
	}
	return max(fewest, 0)
}
