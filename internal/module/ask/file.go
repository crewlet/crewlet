package ask

import (
	"context"
	"slices"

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

// PlanFile is a file that a plan sends, by the argument that names it.
type PlanFile struct {
	Argument string
	File
}

// argsPlace is what stands before an argument's name in a body.
const argsPlace = "args."

// filesOf finds the files that agent's call of t names, each by its argument.
func (a *Asker) filesOf(ctx context.Context, agent string, t *module.Tool, args map[string]any) (map[string]*File, error) {
	out := map[string]*File{}
	for _, g := range t.Args {
		named, ok := args[g.Name].(string)
		if g.Kind != module.ArgFile || !ok {
			continue
		}
		f, err := a.Files(ctx, agent, named)
		if err != nil {
			return nil, err
		}
		out[g.Name] = f
	}
	return out, nil
}

// sent is those of files that a request of p has, in the order of the tool's arguments.
func (p *Plan) sent(t *module.Tool, files map[string]*File) []PlanFile {
	var out []PlanFile
	for _, g := range t.Args {
		has := func(w PlanWrite) bool {
			return slices.ContainsFunc(w.Body, func(b protocol.Piece) bool { return b.File == argsPlace+g.Name })
		}
		if f := files[g.Name]; f != nil && slices.ContainsFunc(p.Writes, has) {
			out = append(out, PlanFile{Argument: g.Name, File: *f})
		}
	}
	return out
}
