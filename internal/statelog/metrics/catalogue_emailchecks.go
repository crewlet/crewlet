package metrics

// emailCheckInstruments is the instruments of the checks of agents' email.
func emailCheckInstruments() []Instrument {
	return []Instrument{
		{
			Name: EmailChecks, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"direction", "word"},
			Shows: "Checks of an email by a model, by `direction` (`in`, `out`) and by the `word` " +
				"they came to: `fine`, `spam` or `attack` for one that came in, `send`, `stop` or a " +
				"rewrite with its reason for one that wants to leave. Where there is none it says " +
				"why, and that email waits: `silent` (the model works and gave none of the words), " +
				"`late`, `crowded` (every slot of its entry was taken), `limited` (its usage limit), " +
				"`signed_out`, `missing` (its program can't be started on this node), `failed`, " +
				"`over_budget`, `budget_unread` (the coordination store did not answer) or `off`. A " +
				"run of any of these is email that stands still: `crewlet email status` says what to do.",
		},
		{
			Name: EmailCheckDuration, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: []string{"direction"},
			Shows: "How long a check of an email takes, both its looks and the wait for a slot " +
				"included, by `direction`. The mail server that brings an email waits 15 s for it. One " +
				"that takes longer is told to come again, and finds the word then: a distribution " +
				"past that is a slow model, or an entry with too few slots (`max_concurrent`).",
		},
	}
}
