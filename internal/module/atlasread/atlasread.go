// Package atlasread reads what a connection has at its vendor for the company's atlas,
// where the module's program tells it.
//
// THE PROGRAM SAYS WHAT IS THERE, AND THE ENGINE WHAT IS RECORDED: every line goes
// through the builder a built-in integration's does ([collect.Builder]), in the
// connection's own voice, about an entry the module may tell of
// ([module.Definition.Tells]) and the part holds.
//
// A module that hosts the company's code may hand its repositories' files over as well, as
// a built-in forge does ([collect.CodeHost]). Which are read and what one declares is the
// atlas's own reader's to say (internal/atlas/codescan, ADR-0136).
package atlasread

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
)

var log = logging.Get("module.atlasread")

// Source is what the program of c's module reads for the atlas: the parts its file has,
// and the files of the repositories that h, where c hosts the company's code, hands over.
// h is nil for any other.
func Source(c *connection.Connection, asker *ask.Asker, h *connection.CodeHost) collect.Source {
	s := source{of: c, asker: asker}
	if h != nil && c.Module.Jobs.CodeHost.Files {
		return &codeSource{source: s, host: h}
	}
	return &s
}

type source struct {
	of    *connection.Connection
	asker *ask.Asker
}

func (s *source) Kind() integration.Kind { return integration.Kind(s.of.Name) }

// On reports whether there is anything to read ([collect.Optional]). A module without is a
// source all the same: that it was read, and has nothing, is what the duty is told.
func (s *source) On(*config.Company) bool { return len(s.of.Module.Atlas.Parts) > 0 }

// Collect asks for each part. One that fails is left as it was, as one the vendor
// refuses and one that is too long are, and the others count; where every part fails
// nothing was read.
func (s *source) Collect(ctx context.Context, in collect.Input) (collect.Read, error) {
	b := collect.NewBuilder(s.Kind(), in.Now)
	parts := s.of.Module.Atlas.Parts
	var failed []error
	for i := range parts {
		p := &parts[i]
		answer, err := s.asker.Atlas(ctx, p)
		if ctx.Err() != nil {
			return collect.Read{}, ctx.Err()
		}
		if err != nil {
			// THE FILE'S WORDS, NEVER THE PROGRAM'S, which an agent may read here:
			// what the program said is for the log.
			left := collect.Unread{Part: p.Label, Detail: p.Needs, Optional: p.Optional,
				Holds: func(c atlas.Claim) bool { return s.of.Module.Atlas.Holds(p, c) }}
			if over, ok := errors.AsType[*ask.Over](err); ok {
				left.Detail, left.Optional = fmt.Sprintf("There are more than %d, which is more than one read takes. None of them is read, "+
					"and what is on the atlas already stays.", over.Than), false
			} else if _, refused := errors.AsType[*ask.Refused](err); !refused {
				failed = append(failed, fmt.Errorf("%s: %w", p.Label, err))
				left.Detail, left.Optional = "The module's program gave no answer. It is asked again at the next read.", false
			}
			log.WarnContext(ctx, "module_atlas_part_unread", "connection", s.of.Name, "part", p.Name, "error", err.Error())
			b.Unread(left)
			continue
		}
		b.Calls(answer.Calls)
		found := false
		for n, e := range answer.Entries {
			if e.At == "" {
				e.At = fmt.Sprintf("entries[%d]", n)
			}
			found = s.tell(b, p, e) || found
		}
		if found {
			s.does(b, p)
		}
	}
	if len(failed) == len(parts) {
		return collect.Read{}, errors.Join(failed...)
	}
	return b.Read(), nil
}

// does says of the connection's account what the vendor does for the company, now that
// p has something there.
func (s *source) does(b *collect.Builder, p *module.AtlasPart) {
	if len(p.Does) == 0 {
		return
	}
	account, ok := b.Names(p.Name, atlas.KindAccount, s.of.AtlasAccount().Key())
	if !ok {
		return
	}
	for _, does := range p.Does {
		b.Says(p.Name, account, atlas.FactCapability, string(does))
	}
}

// key is the key that a program gave. An account without one is the connection's own,
// whose key the engine makes of the settings: a program that had to make it as well would
// tell of a second account wherever the two differ.
func (s *source) key(kind atlas.Kind, given string) string {
	if kind == atlas.KindAccount && given == "" {
		return s.of.AtlasAccount().Key()
	}
	return given
}

// tell puts what e says before the builder, and reports whether p has something there.
func (s *source) tell(b *collect.Builder, p *module.AtlasPart, e ask.AtlasEntry) (found bool) {
	where := p.Name + ": " + e.At
	e.Key = s.key(e.Kind, e.Key)
	subject, ok := b.Names(where, e.Kind, e.Key)
	if !ok {
		return false
	}
	if err := s.of.Module.Tells(subject); err != nil {
		b.Withhold(where, err)
		return false
	}
	holds := func(facet atlas.Facet, value string) bool {
		if s.of.Module.Atlas.Holds(p, atlas.Claim{Subject: subject, Facet: facet, Value: atlas.Value{Text: value}}) {
			return true
		}
		// ELSE A REFUSAL OF THIS PART WOULD NOT KEEP IT, and one of another would.
		b.Withhold(where, fmt.Errorf("holds has no such claim about a %s in this part", e.Kind))
		return false
	}
	if (!e.Named || len(e.Says) > 0) && !holds(atlas.Facet{}, "") {
		return false
	}
	if !e.Named {
		_, there := b.Ref(where, e.Kind, e.Key)
		found = there && e.Kind != atlas.KindAccount // which every connection has
	}
	for _, f := range slices.Sorted(maps.Keys(e.Says)) {
		fact, raw := atlas.Fact(f), e.Says[f]
		if fact.Spec().Type == atlas.TypeLabel {
			raw = collect.PlainLabel(raw)
		}
		if fact != atlas.FactCapability || holds(atlas.Facet{Fact: fact}, raw) {
			b.Says(where, subject, fact, raw)
		}
	}
	for _, r := range e.Relates {
		if to, ok := b.Names(where, r.To.Kind, s.key(r.To.Kind, r.To.Key)); ok && holds(atlas.Facet{Relation: r.As, Target: atlas.Target{Entry: to}}, "") {
			b.Relates(where, subject, r.As, to)
		}
	}
	return found
}
