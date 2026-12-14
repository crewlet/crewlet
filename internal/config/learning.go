package config

// Learning configures what a seat keeps of its own work: the episode each
// finished turn writes, and how long the hourly retention pass keeps it. A
// seat's notes are its own to write, with reflect_and_persist.
//
// It needs a store; with none the engine logs a disabled notice and skips the
// learning tools rather than failing.
type Learning struct {
	// Enabled is the master switch for the whole subsystem.
	Enabled Toggle `yaml:"enabled,omitempty" json:"enabled,omitzero" desc:"Master switch for agent learning (default on)."`

	Episodic         Episodic         `yaml:"episodic,omitempty" json:"episodic"`
	EpisodeLifecycle EpisodeLifecycle `yaml:"episode_lifecycle,omitempty" json:"episode_lifecycle"`
}

// DefaultLearning is the subsystem's shipped defaults.
func DefaultLearning() Learning {
	return Learning{
		Episodic:         Episodic{RetrievalLimit: 5},
		EpisodeLifecycle: DefaultEpisodeLifecycle(),
	}
}

// On reports whether the subsystem runs, applying the true default.
func (l *Learning) On() bool { return l.Enabled.Or(true) }

func (l *Learning) validate(path Path) error {
	var p problems
	p.wrap(l.Episodic.validate(at(path, "episodic")))
	p.wrap(l.EpisodeLifecycle.validate(at(path, "episode_lifecycle")))
	return p.err()
}

// maxRetrievalLimit bounds one episode query's result set. Beyond this the
// hits stop being recall and start being a transcript that crowds the task
// out of the prompt.
const maxRetrievalLimit = 20

// Episodic is episodic-memory read settings.
type Episodic struct {
	// RetrievalLimit is the default number of hits an episode query
	// returns.
	RetrievalLimit int `yaml:"retrieval_limit,omitempty" json:"retrieval_limit,omitempty" js:"min=1;max=20" desc:"Episode-query hits returned (1..20)."`
}

func (e *Episodic) validate(path Path) error {
	var p problems
	if e.RetrievalLimit < 1 || e.RetrievalLimit > maxRetrievalLimit {
		p.add(at(path, "retrieval_limit"), ErrOutOfRange,
			"must be 1..%d, got %d", maxRetrievalLimit, e.RetrievalLimit)
	}
	return p.err()
}

// EpisodeLifecycle bounds a seat's episodes: the hourly retention pass drops
// mid-state rows and tool-free rows past their horizons, then the oldest rows
// past the per-seat count.
type EpisodeLifecycle struct {
	// MaxRawEpisodesPerAgent is how many episodes a seat keeps; the pass
	// deletes the oldest past it. It bounds the turn-start recall scan,
	// which reads every embedded row a seat owns.
	MaxRawEpisodesPerAgent int `yaml:"max_raw_episodes_per_agent,omitempty" json:"max_raw_episodes_per_agent,omitempty" js:"min=1" desc:"Episodes a seat keeps; the oldest past it are deleted."`

	// NonTerminalMaxAgeDays drops mid-state rows: a self_iterate round is
	// half a turn, and in recall it is noise beside finished ones.
	NonTerminalMaxAgeDays int `yaml:"non_terminal_max_age_days,omitempty" json:"non_terminal_max_age_days,omitempty" js:"min=1" desc:"Age at which mid-state episodes are dropped."`

	// ToolFreeMaxAgeDays drops turns that called no tools: a conversation,
	// whose value as similar prior work decays with its thread.
	ToolFreeMaxAgeDays int `yaml:"tool_free_max_age_days,omitempty" json:"tool_free_max_age_days,omitempty" js:"min=1" desc:"Age at which turns that called no tools are dropped."`
}

// DefaultEpisodeLifecycle is the shipped defaults; internal/learning's own
// defaults are held to them by a test.
func DefaultEpisodeLifecycle() EpisodeLifecycle {
	return EpisodeLifecycle{
		MaxRawEpisodesPerAgent: 500,
		NonTerminalMaxAgeDays:  14,
		ToolFreeMaxAgeDays:     90,
	}
}

func (e *EpisodeLifecycle) validate(path Path) error {
	var p problems
	p.wrap(positive(path, "max_raw_episodes_per_agent", e.MaxRawEpisodesPerAgent))
	p.wrap(positive(path, "non_terminal_max_age_days", e.NonTerminalMaxAgeDays))
	p.wrap(positive(path, "tool_free_max_age_days", e.ToolFreeMaxAgeDays))
	return p.err()
}

// ---- shared numeric checks ------------------------------------------- //
//
// A count that must be at least one, or one that may be zero. Written once
// per shape so two errors about different fields read alike.

func positive(path Path, field string, value int) error {
	if value < 1 {
		return fault(at(path, field), ErrOutOfRange, "must be at least 1, got %d", value)
	}
	return nil
}

func nonNegative(path Path, field string, value int) error {
	if value < 0 {
		return fault(at(path, field), ErrOutOfRange, "must not be negative, got %d", value)
	}
	return nil
}
