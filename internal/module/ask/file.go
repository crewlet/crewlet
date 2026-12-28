package ask

import (
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// A FILE THAT A CALL NAMES IS NEVER THE PROGRAM'S. It hears what the file is, and a plan of
// its says which request has it. The engine reads it once somebody allowed that.

// File is one of an agent's shared files.
type File struct {
	call.File

	// Artifact and Path are where it is kept, and Version is which one of the artifact's
	// has it, zero where it stands beside them all: so somebody can look at it.
	Artifact, Path string
	Version        int
}

// PlanFile is a file of a call's, by the argument that names it.
type PlanFile struct {
	Argument string

	// Nth is which one it is of a list, from 1, and zero for an argument that is one file.
	Nth int

	File
}

// Place is where the call has it: image, or shots[0] for the first of a list.
func (f *PlanFile) Place() string {
	if f.Nth == 0 {
		return f.Argument
	}
	return fmt.Sprintf("%s[%d]", f.Argument, f.Nth-1)
}

// argsPlace is what stands before a file's place in a body.
const argsPlace = "args."

// filesOf finds the files that agent's call of t names, in the order of its arguments, and of
// each list. It is never nil: a call that names none is one that may send none.
func (a *Asker) filesOf(ctx context.Context, agent string, t *module.Tool, args map[string]any) ([]PlanFile, error) {
	out := []PlanFile{}
	for _, g := range t.Args {
		var named []any
		switch v := args[g.Name]; {
		case v == nil:
		case g.Kind == module.ArgFile:
			named = []any{v}
		case g.Kind == module.ArgFiles:
			named, _ = v.([]any)
		}
		if len(out)+len(named) > module.MaxFiles {
			return nil, growth.Refuse(growth.RefusedInvalid, fmt.Sprintf("a call takes %d files at most, in all its arguments together.",
				module.MaxFiles))
		}
		first := len(out)
		for i, one := range named {
			ref, _ := one.(string)
			f, err := a.Files(ctx, agent, ref)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(out[first:], func(o PlanFile) bool { return o.Artifact == f.Artifact && o.Path == f.Path }) {
				return nil, growth.Refuse(growth.RefusedInvalid, fmt.Sprintf("%s has %s twice, and takes each file once.", g.Name, ref))
			}
			is := PlanFile{Argument: g.Name, File: *f}
			if g.Kind == module.ArgFiles {
				is.Nth = i + 1
			}
			out = append(out, is)
		}
	}
	return out, nil
}

// heard is what the program learns of files, by their arguments: what each is ([call.File]),
// and never where it is kept.
func heard(files []PlanFile) map[string]any {
	out := map[string]any{}
	for _, f := range files {
		if f.Nth == 0 {
			out[f.Argument] = f.File.File
			continue
		}
		before, _ := out[f.Argument].([]call.File)
		out[f.Argument] = append(before, f.File.File)
	}
	return out
}

// sent is those of files that a request of p has.
func (p *Plan) sent(files []PlanFile) []PlanFile {
	var out []PlanFile
	for _, f := range files {
		has := func(w PlanWrite) bool {
			return slices.ContainsFunc(w.Body, func(b protocol.Piece) bool { return b.File == argsPlace+f.Place() })
		}
		if slices.ContainsFunc(p.Writes, has) {
			out = append(out, f)
		}
	}
	return out
}
