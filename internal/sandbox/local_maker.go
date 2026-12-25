package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/google/uuid"
)

// makerRecord is the box's record of what made it ([boxMaker]).
const makerRecord = "maker.json"

// EngineID answers the id of this engine among those on its host. SEVERAL MAY
// SHARE A BOX ROOT, two companies on one machine at the default one for instance,
// and each has the runs and checks of its own boxes alone: a box judged by
// another's records is one no run names, and would be deleted under its job. AN
// ERROR IS AN ID THAT COULD NOT BE READ, by which nothing is judged and no box is
// made; it names the file and what to do, and the next ask reads it anew. Nil is an
// engine alone on its root.
type EngineID func() (uuid.UUID, error)

func (e EngineID) id() (uuid.UUID, error) {
	if e == nil {
		return uuid.Nil, nil
	}
	id, err := e()
	if err != nil {
		return uuid.Nil, fmt.Errorf("this node cannot tell its own boxes from another engine's: %w", err)
	}
	return id, nil
}

// boxMaker is what made a box, recorded before anything runs in it and never
// changed: the engine ([EngineID]), and which container runtime holds its
// container. NO OTHER RUNTIME CAN REMOVE THE CONTAINER OR SAY THAT IT IS GONE:
// asked, one that never had it answers as one that let it go, and the box's files
// would be deleted under a job still running over them.
type boxMaker struct {
	Engine uuid.UUID `json:"engine,omitzero"`

	// Runtime is [containerCLI.holder], "" for a direct box, and CLI the runtime's
	// command, by which a person finds it again.
	Runtime string `json:"runtime,omitempty"`
	CLI     string `json:"cli,omitempty"`
}

// errRuntimeElsewhere is a box whose container this backend's runtime does not
// hold, or whose record does not say which one does.
var errRuntimeElsewhere = errors.New("sandbox: this node reaches no container runtime that holds the box's container")

// makerFile records what made the box ([boxMaker]).
func (l boxLayout) makerFile() string { return filepath.Join(l.records(), makerRecord) }

// maker is what this backend records on each box it makes.
func (l *Local) maker() (boxMaker, error) {
	engine, err := l.opts.Engine.id()
	if err != nil {
		return boxMaker{}, err
	}
	made := boxMaker{Engine: engine, Runtime: l.cli.holder()}
	if made.Runtime != "" {
		made.CLI = filepath.Base(l.cli.path)
	}
	return made, nil
}

// writeMaker writes a box's record of what made it.
func writeMaker(l boxLayout, made boxMaker) error {
	blob, err := json.Marshal(made)
	if err != nil {
		return fmt.Errorf("encoding what made the box: %w", err)
	}
	if err := writeRecord(l, makerRecord, blob); err != nil {
		return fmt.Errorf("writing %q: %w", l.makerFile(), err)
	}
	return nil
}

// recordedMaker is what a box records made it: [fs.ErrNotExist] where it records
// nothing, any other error a record that could not be used.
func recordedMaker(l boxLayout) (boxMaker, error) {
	blob, err := readRecord(l, makerRecord)
	if err != nil {
		return boxMaker{}, err
	}
	var made boxMaker
	if err := json.Unmarshal(blob, &made); err != nil {
		return boxMaker{}, fmt.Errorf("reading %q: %w", l.makerFile(), err)
	}
	return made, nil
}

// reaches reports whether this backend can end a box: nil for every box in the
// direct cell, whose processes any engine on the host finds, and for a container
// box only where this backend's runtime is the one that holds its container.
// A box that does not say is [errRuntimeElsewhere] too: left, never guessed at.
func (l *Local) reaches(layout boxLayout) error {
	if l.opts.Placement != Container {
		return nil
	}
	made, err := recordedMaker(layout)
	switch {
	case err != nil:
		// ITS WORDS ALONE: wrapped, a missing record would read as a missing box.
		return fmt.Errorf("%w: box %s does not say which one: %s", errRuntimeElsewhere, layout.id, err.Error())
	case made.Runtime != l.cli.holder():
		return fmt.Errorf("%w: box %s was made through %s, set up as this node does not run it now",
			errRuntimeElsewhere, layout.id, made.CLI)
	}
	return nil
}

// ownBoxes are the boxes of [Local.recordedBoxes] this backend's engine made. One
// that does not say whose it is, is not among them.
func (l *Local) ownBoxes() ([]recordedBox, error) {
	engine, err := l.opts.Engine.id()
	if err != nil {
		return nil, err
	}
	boxes, err := l.recordedBoxes()
	return slices.DeleteFunc(boxes, func(b recordedBox) bool {
		return !madeByEngine(b.layout, engine)
	}), err
}

// madeByEngine reports whether a box records that engine made it.
func madeByEngine(layout boxLayout, engine uuid.UUID) bool {
	made, err := recordedMaker(layout)
	return err == nil && made.Engine == engine
}

// tells reports whether this cell can tell what became of a box: the one its
// container's runtime is this cell's, or that has none and this is the direct
// cell. A box that records nothing at all is one a crash cut off before anything
// ran in it, which either cell sees idle.
func (l *Local) tells(layout boxLayout, recorded bool) bool {
	made, err := recordedMaker(layout)
	if absent(err) {
		return !recorded
	}
	return err == nil && made.Runtime == l.cli.holder()
}

// Reaches reports whether this backend can end box id where it says it is one of
// its cell's ([Local.reaches]).
func (l *Local) Reaches(id string) bool {
	layout, err := l.layout(id)
	return err == nil && l.reaches(layout) == nil
}
