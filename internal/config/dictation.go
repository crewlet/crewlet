package config

import "strings"

// ---- dictation -------------------------------------------------------------- //

// Dictation is this node's half of voice dictation: whether it hands out the
// recognizer that a person's browser runs (internal/speech), and where its
// files live. Every field is optional and the zero block is dictation on, with
// no setup.
type Dictation struct {
	// Enabled switches dictation on this node. Unset is on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty" desc:"Whether this node offers voice dictation, whose recognizer runs in the person's browser. Unset = true: no key, vendor or download step is needed, and what a person says never leaves their computer."`

	// RecognizerDir is a prepared recognizer, for a host with no route to
	// where its files are published.
	RecognizerDir string `yaml:"recognizer_dir,omitempty" json:"recognizer_dir,omitempty" js:"maxlen=4096" desc:"Directory holding dictation's files, as crewlet speech prepare -dir writes them; read, never written. Set, the node downloads nothing and offers the languages that are there. Relative paths are resolved against store.path's directory. Empty uses what the container image brings, and downloads a language into the data directory when somebody first asks for it."`
}

// IsZero lets an unset block drop out of a JSON round trip.
func (d Dictation) IsZero() bool { return d.Enabled == nil && d.RecognizerDir == "" }

// On reports whether this node offers dictation.
func (d Dictation) On() bool { return d.Enabled == nil || *d.Enabled }

// RecognizerDirFor is [Dictation.RecognizerDir] with a relative value
// resolved against the store's directory, as [Store.SnapshotDirFor] resolves
// its own; "" when unset.
func (d Dictation) RecognizerDirFor(store Store) string {
	if strings.TrimSpace(d.RecognizerDir) == "" {
		return ""
	}
	return besideStore(store.Path, d.RecognizerDir, "")
}

func (d *Dictation) validate(path Path) error {
	var p problems
	if len(d.RecognizerDir) > 4096 {
		p.add(at(path, "recognizer_dir"), ErrOutOfRange, "is %d characters, longer than 4096", len(d.RecognizerDir))
	}
	return p.err()
}
