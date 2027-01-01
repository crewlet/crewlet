package config

import (
	"maps"
	"slices"
)

// ProviderJob is the work a written providers.llm reference points at a model:
// a seat's executor or one of its satellites, or a helper's.
type ProviderJob string

const (
	// JobExecutor is a seat's `llm`: its executor's chain, and the chain
	// every satellite that names none falls back to.
	JobExecutor ProviderJob = "executor"
	// JobReview is a seat's reviewer chain, written flat (`llm_review`) or
	// inside the `llm` mapping (`llm.review`), as every satellite is.
	JobReview ProviderJob = "review"
	// JobIntake is a seat's chain for its intake (ADR-0169).
	JobIntake ProviderJob = "intake"
	// JobAssistant is `assistant.model`, the model Ask Crewlet runs on.
	JobAssistant ProviderJob = "assistant"
	// JobAdvisor is `advisor.model`, the model the Advisor explains its
	// findings with.
	JobAdvisor ProviderJob = "advisor"
	// JobEmailCheck is `email.checks.model`, the model that reads every email.
	JobEmailCheck ProviderJob = "email_check"
	// JobEmailSecondCheck is `email.checks.second_model`, the model that has to
	// agree before an email that comes in is refused.
	JobEmailSecondCheck ProviderJob = "email_second_check"
)

// ProviderJobs is the closed set.
var ProviderJobs = []ProviderJob{
	JobExecutor, JobReview, JobIntake, JobAssistant, JobAdvisor, JobEmailCheck, JobEmailSecondCheck,
}

// Valid reports whether j is one of [ProviderJobs].
func (j ProviderJob) Valid() bool { return slices.Contains(ProviderJobs, j) }

// ProviderReference is one field of the document that names providers.llm
// entries: where it is written, whose it is, the job it points at a model,
// and the whole chain it writes.
type ProviderReference struct {
	// Seat is the handle of the seat that wrote it, and "" for the
	// helpers' fields and a fleet's members.
	Seat string `json:"seat"`
	// Fleet is the fleet whose members these are, where Job is "".
	Fleet string `json:"fleet,omitempty"`
	// Job is the work the field points at a model, and "" for a fleet's
	// members, which are no job's but every job's on the fleet.
	Job ProviderJob `json:"job"`
	// Segments is the WRITTEN field, as a problem's segments are:
	// ["units", 0, "roles", 2, "llm_review"], ["roles", 0, "llm", "review"]
	// or ["assistant", "model"].
	Segments Path `json:"segments"`
	// Chain is the whole chain the field writes, in its order, the key
	// asked about included.
	Chain []string `json:"chain"`
}

// ProviderReferences is every field of the document that names the
// providers.llm entry key, in document order: each seat's `llm` and its
// satellites, at any depth, then each helper's model ([Company.HelperModels])
// and each fleet's members, by key. A fleet's own references are asked as
// [FleetRef](key).
//
// It reports the WRITTEN fields, not resolved chains: a flat satellite beats
// the same phase in the `llm` mapping, but the shadowed field is still what a
// removal must edit (phase.ResolveWithSource says what a job runs on). The
// mapping's default is `llm` when alone and `llm.default`
// beside another, the stored form ([PhaseLLM.MarshalYAML]).
func (c *Company) ProviderReferences(key string) []ProviderReference {
	var out []ProviderReference
	for _, ref := range c.providerReferences() {
		if slices.Contains(ref.Chain, key) {
			out = append(out, ref)
		}
	}
	return out
}

// providerReferences is every written field that names providers.llm
// entries, whatever entries it names: [Company.ProviderReferences] before it
// is narrowed to one key. A field written empty is no reference.
func (c *Company) providerReferences() []ProviderReference {
	var out []ProviderReference
	add := func(seat string, job ProviderJob, path Path, chain []string) {
		if len(chain) == 0 {
			return
		}
		out = append(out, ProviderReference{Seat: seat, Job: job, Segments: path,
			Chain: slices.Clone(chain)})
	}
	for role, path := range c.EachRole() {
		seat := role.IdentityKey()
		llm := at(path, "llm")
		executor := llm
		if !role.LLM.onlyDefault() {
			executor = at(llm, "default")
		}
		add(seat, JobExecutor, executor, role.LLM.Default)
		add(seat, JobReview, at(llm, "review"), role.LLM.Review)
		add(seat, JobIntake, at(llm, "intake"), role.LLM.Intake)
		add(seat, JobReview, at(path, "llm_review"), role.LLMReview)
		add(seat, JobIntake, at(path, "llm_intake"), role.LLMIntake)
	}
	for _, h := range c.HelperModels() {
		if h.Ref != "" {
			add("", h.Job, h.Path, []string{h.Ref})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(c.Providers.LLMFleets)) {
		if members := c.Providers.LLMFleets[key].Members; len(members) > 0 {
			out = append(out, ProviderReference{Fleet: key,
				Segments: at(fleetPath(key), "members"), Chain: slices.Clone(members)})
		}
	}
	return out
}
