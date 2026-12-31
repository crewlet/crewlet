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
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/words"
)

var log = logging.Get("module.atlasread")

// Source is what the program of c's module reads for the atlas: the parts its file has,
// and the files of the repositories that h, where c hosts the company's code, hands over.
// h is nil for any other. stays is asked before each request, and its error ends the
// read ([collect.ErrLeaving] where c is being disconnected); nil never ends one.
func Source(c *connection.Connection, asker *ask.Asker, h *connection.CodeHost,
	stays func(context.Context) error) collect.Source {

	if stays == nil {
		stays = func(context.Context) error { return nil }
	}
	s := source{of: c, asker: asker, stays: stays}
	if h != nil && c.Module.Jobs.CodeHost.Files {
		return &codeSource{source: s, host: h}
	}
	return &s
}

type source struct {
	of    *connection.Connection
	asker *ask.Asker
	stays func(context.Context) error
}

func (s *source) Kind() integration.Kind { return integration.Kind(s.of.Name) }

// On reports whether there is anything to read ([collect.Optional]). A module without is a
// source all the same: that it was read, and has nothing, is what the duty is told.
func (s *source) On(*config.Company) bool { return len(s.of.Module.Atlas.Parts) > 0 }

// Collect asks for each part. One that fails is left as it was, as one the vendor
// refuses and one that is too long are, and the others count; where every part fails
// nothing was read. WITH NOBODY TO LOOK AS there is nothing to read with, as where the
// company gave no credential.
func (s *source) Collect(ctx context.Context, in collect.Input) (collect.Read, error) {
	b := collect.NewBuilder(s.Kind(), in.Now)
	parts := s.of.Module.Atlas.Parts
	var failed []error
	for i := range parts {
		p := &parts[i]
		if err := s.stays(ctx); err != nil {
			return collect.Read{}, fmt.Errorf("%s: %w", s.of.Name, err)
		}
		answer, err := s.asker.Atlas(ctx, p)
		if ctx.Err() != nil {
			return collect.Read{}, ctx.Err()
		}
		if errors.Is(err, ask.ErrNobody) {
			return collect.Read{}, fmt.Errorf("%s: %w: %w", s.of.Name, integration.ErrNotConfigured, err)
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
			level := slog.LevelWarn
			if left.Optional {
				// REFUSED AS THE COMPANY LEFT IT: it need not allow the part, and is told
				// so where the atlas is read, not at every read.
				level = slog.LevelDebug
			}
			log.Log(ctx, level, "module_atlas_part_unread", "connection", s.of.Name, "part", p.Name, "error", err.Error())
			b.Unread(left)
			continue
		}
		b.Calls(answer.Calls)
		found, told := false, map[atlas.Ref]bool{}
		for n, e := range answer.Entries {
			if e.At == "" {
				e.At = fmt.Sprintf("entries[%d]", n)
			}
			found = s.tell(b, p, e, told) || found
		}
		if found {
			s.does(b, p)
		}
		if left, some := s.left(b, p, answer, told); some {
			b.Unread(left)
		}
	}
	if len(failed) == len(parts) {
		return collect.Read{}, errors.Join(failed...)
	}
	return b.Read(), nil
}

// left is what stays as an earlier read left it though p was read: what the program could
// not read of p, and where there may be more, all that this read did not tell. told is what
// it did.
func (s *source) left(b *collect.Builder, p *module.AtlasPart, answer *ask.AtlasAnswer, told map[atlas.Ref]bool) (left collect.Unread, some bool) {
	var unread []atlas.Ref
	for n, u := range answer.Unread {
		if r, ok := b.Names(fmt.Sprintf("%s: unread[%d]", p.Name, n), u.Kind, s.key(u.Kind, u.Key)); ok {
			unread = append(unread, r)
		}
	}
	if len(unread) == 0 && !answer.More {
		return left, false
	}
	title := s.of.Module.Title
	var details []string
	if n := len(unread); n > 0 {
		details = append(details, fmt.Sprintf("%s not read: no account there is allowed %s, or %s refused. What the atlas has of that stays.",
			words.Count(n, "entry was", "entries were"), p.Needs, title))
	}
	switch {
	case answer.More && s.of.Module.Program.AsAgents:
		details = append(details, fmt.Sprintf("Not every agent's account at %s could be read through, and what only theirs reach stays as an "+
			"earlier read left it. Look at each agent's setup on the integration's Agents tab.", title))
	case answer.More:
		details = append(details, "There may be more than the module could read, and what it did not reach stays as an earlier read left it.")
	}
	return collect.Unread{Part: p.Label, Detail: strings.Join(details, " "), Optional: p.Optional && !answer.More,
		Holds: func(c atlas.Claim) bool {
			return s.of.Module.Atlas.Holds(p, c) && (missed(c, unread) || answer.More && !settled(c, told))
		}}, true
}

// ends are the entries that c is about: its own, and the one a line goes to.
func ends(c atlas.Claim) []atlas.Ref {
	if c.Facet.Kind == atlas.FacetRelation {
		return []atlas.Ref{c.Subject, c.Facet.Target.Entry}
	}
	return []atlas.Ref{c.Subject}
}

// missed reports whether c is about one of unread, or about what stands under its key.
// What the vendor does for the company is said for all a part has, so for these as well.
func missed(c atlas.Claim, unread []atlas.Ref) bool {
	if capability(c) {
		return len(unread) > 0
	}
	return slices.ContainsFunc(ends(c), func(r atlas.Ref) bool {
		return slices.ContainsFunc(unread, func(u atlas.Ref) bool {
			rest, under := strings.CutPrefix(r.Key, u.Key)
			return r == u || under && rest != "" && strings.ContainsRune("#/", rune(rest[0]))
		})
	})
}

// settled reports whether a read that told of told has said all there is to c, though it
// may not have reached everything: it told of c's entry. ANYTHING ABOUT A PIPELINE is
// settled by who read that one, or all of what it builds: an address that another pipeline
// deploys to as well was told without a word about this one.
func settled(c atlas.Claim, told map[atlas.Ref]bool) bool {
	if capability(c) {
		return false
	}
	for _, r := range ends(c) {
		if r.Kind == atlas.KindPipeline {
			builds, _, _ := strings.Cut(r.Key, "#")
			return told[r] || told[atlas.Ref{Kind: atlas.KindRepository, Key: builds}]
		}
	}
	return told[c.Subject]
}

func capability(c atlas.Claim) bool {
	return c.Subject.Kind == atlas.KindAccount && c.Facet.Fact == atlas.FactCapability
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

// tell puts what e says before the builder, notes in told which entry it is of, and
// reports whether p has something there.
func (s *source) tell(b *collect.Builder, p *module.AtlasPart, e ask.AtlasEntry, told map[atlas.Ref]bool) (found bool) {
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
	told[subject] = true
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
