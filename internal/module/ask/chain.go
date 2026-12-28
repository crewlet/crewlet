package ask

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// A REQUEST OF A PLAN CAN NEED WHAT AN EARLIER ONE BRINGS: the campaign that an ad set goes
// into, the edit that a release is written to. Nobody knows that id as the plan is allowed,
// so the plan names it ([protocol.Piece.From]), whoever allows it reads the name in its
// place, and the engine puts in what the answer says. The program sees nothing of it.
//
// ONLY AN ID, by the rule that an account's and a target's have ([IsRef]): it reads the same
// wherever it stands, so nobody has to say how it is escaped, and none of an app's words can
// end a text or an address and begin another.

// requests are those of p, in their order, and the one that would undo them last.
func (p *Plan) requests() []*PlanWrite {
	out := make([]*PlanWrite, 0, len(p.Writes)+1)
	for i := range p.Writes {
		out = append(out, &p.Writes[i])
	}
	if p.Undo != nil {
		out = append(out, p.Undo)
	}
	return out
}

// judgeChain holds what p's requests need of each other to what the earlier ones bring.
func (p *Plan) judgeChain() error {
	named, brings := map[string]bool{}, map[string]bool{}
	for i := range p.Writes {
		w := &p.Writes[i]
		needs, err := w.needs(brings)
		switch {
		case err != nil:
			return err
		case needs && p.Each:
			return errors.New("has each request stand by itself, and one that needs what another brings")
		case w.Name == "":
			continue
		case !module.IsName(w.Name):
			return fmt.Errorf("calls a request %q, and a name is small letters, digits and single underscores, at most %d", w.Name, module.MaxName)
		case named[w.Name]:
			return fmt.Errorf("calls two requests %q", w.Name)
		}
		named[w.Name] = true
		for name := range w.Answer {
			brings[w.Name+"."+name] = true
		}
	}
	switch u := p.Undo; {
	case p.Staged && p.Each:
		return errors.New("is staged, so none of its requests stands by itself: leave out each")
	case p.Staged && len(p.Writes) < 2:
		return errors.New("is staged with one request, which takes effect at once: leave out staged")
	case u == nil:
		return nil
	case !p.Staged:
		return errors.New("has undo, which throws away what isn't in effect yet: it goes with staged")
	case u.Name != "" || len(u.Answer) > 0 || slices.ContainsFunc(u.Body, func(b protocol.Piece) bool { return b.File != "" }):
		return errors.New("has an undo with a name, an answer or a file, and nothing comes after it")
	}
	if err := p.Undo.judge(true); err != nil {
		return err
	}
	_, err := p.Undo.needs(brings)
	return err
}

// needs reports whether w needs an id of an earlier request, and refuses one that none brings.
func (w *PlanWrite) needs(brings map[string]bool) (bool, error) {
	has := false
	for _, piece := range slices.Concat([]protocol.Piece(w.Address), w.Body) {
		if has = has || piece.From != ""; piece.From == "" || brings[piece.From] {
			continue
		}
		return false, fmt.Errorf("has a request that needs %q, and no earlier one brings it: that is the name of a request and one under its "+
			"answer, as edit.id (there is %s)", piece.From, orNone(brings))
	}
	return has, nil
}

func orNone(of map[string]bool) string {
	if len(of) == 0 {
		return "none"
	}
	return strings.Join(slices.Sorted(maps.Keys(of)), ", ")
}

// place puts w's address together. NO ID IS PART OF A HOST'S NAME: whom a request goes to is
// known before anybody is asked.
func (w *PlanWrite) place() ([]call.Blank, error) {
	var url []byte
	var blanks []call.Blank
	for _, piece := range w.Address {
		if piece.From == "" {
			url = append(url, piece.Text...)
			continue
		}
		if _, behind, _ := strings.Cut(string(url), "://"); !strings.Contains(behind, "/") {
			return nil, fmt.Errorf("has a request with %q before the path of its address, where only the host is", piece.From)
		}
		url, blanks = call.Append(url, blanks, piece.From)
	}
	w.URL = string(url)
	return blanks, nil
}
