package metrics

// emailInstruments is the instruments of agents' email.
func emailInstruments() []Instrument {
	return []Instrument{
		{
			Name: EmailWorkerRuns, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"job", "outcome"},
			Shows: "The walled-off processes that take emails in, open one or carry one, by `job` and " +
				"by how each ended. There is one for each `proof`, `reading` and `deliver`, and one " +
				"`talk` at a time, which has every connection from another mail server: where it ends " +
				"these are cut, and it ends `stopped` with the engine. `done` is an answer. `crashed`, " +
				"`out_of_room`, `out_of_time` and `lied` are an email that was refused, a delivery that " +
				"broke off, or every connection of a `talk`, because its process fell over it, needed " +
				"too much, or said what it could not have: any `lied` is worth a look, since somebody " +
				"may have got into one. " +
				"`unfit` is an email of Crewlet's own that no server takes as it is written, which " +
				"is a fault in Crewlet. `stopped`, `killed`, `not_started`, `not_held` and `failed` " +
				"say nothing about the email, which is tried again: a run of `not_started` or " +
				"`not_held` is this machine, and takes no email any more.",
		},
		{
			Name: EmailWorkerDuration, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: []string{"job"},
			Shows: "How long such a process took, from its start to its answer, where it gave one. A " +
				"`proof` waits for the DNS and a `deliver` for the other server. A `reading` waits for " +
				"nobody, so one that gets slower is this machine.",
		},
		{
			Name: EmailDNSQuestions, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"kind", "outcome"},
			Shows: "The DNS questions that it took to prove who wrote an email, by what was asked for " +
				"(`txt`, `mx`, `ip4`, `ip6`, `ptr`) and what came of it: `records`, `none`, or `silence` " +
				"where nobody said. An email that hangs on a silent answer is asked to come again later, " +
				"so a run of `silence` is email that does not arrive: look at this machine's DNS servers.",
		},
	}
}
