package metrics

// emailInstruments is the instruments of agents' email.
func emailInstruments() []Instrument {
	return []Instrument{
		{
			Name: EmailDoorOpen, Kind: KindGauge, Unit: UnitCount,
			Shows: "Whether this mail server's door is open: 1 while it is, and 0 while one of its " +
				"tests keeps it shut. There is none where the company has no email, or this node is no " +
				"mail server. A 0 on every node is a company that nobody can write to: other mail servers " +
				"keep their emails and come again for some days. A 1 is not yet a server that takes " +
				"email: while a checking model can't be asked, no DNS server answers it, or there is no room " +
				"for an email, an open door tells everybody to come again, and once the mail server's name " +
				"leads to another address nobody comes to it. Strangers it tells so too while " +
				"others have all the connections, or all the places at the check, that strangers may have. " +
				"The alarm `email_not_taken` counts all of it, and `crewlet email status` says which test it " +
				"is and what to do.",
		},
		{
			Name: EmailConnections, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"outcome"},
			Shows: "Connections to this server's port for email, by what became of each: `open` (it began to " +
				"bring an email), `silent` (it brought none, as a load balancer that looks whether the " +
				"server is well, or said nothing while others found no room), or turned away with \"try " +
				"again later\", as `closed` (no email is taken at the moment), `private_client` (it " +
				"brought one from an address inside a network), `no_proxy_line` (a load balancer of " +
				"`mail.trusted_proxies` didn't say whose connection it is), `unlisted_proxy` (one that " +
				"isn't listed there said it), `busy` (200 are open already, or the 180 that strangers may " +
				"have) or `network_busy` (too many from one network). A run of `private_client`, " +
				"`no_proxy_line` or `unlisted_proxy` with no `open` is a load balancer or a router " +
				"that hides who comes, and no email arrives: have it hand connections on with the " +
				"address they came from, or say it in the PROXY protocol and list its address.",
		},
		{
			Name: EmailMessages, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"outcome"},
			Shows: "Emails that other mail servers brought, and recipients of one that was turned away before " +
				"its text, by what the other mail server heard. `accepted`, `held` (an agent does not " +
				"get it), `dropped` (somebody else than the listed system or site wrote to its address, " +
				"and nothing is kept), `automatic`, `returned` and `again` are a yes. `alone`, " +
				"`unfinished` and what begins with `later_` are \"try again later\", by who had no " +
				"answer: `later_dns`, `later_word` (the check needs more time), `later_checks`, " +
				"`later_book`, `later_directory`, `later_server`, `later_place` (others had every place " +
				"at the check that it could have), `later_room`, `later_closed` (this server stopped " +
				"taking email while it was brought) or " +
				"`later_fault`, a fault in Crewlet. All others are a no for good, by the rule that said " +
				"it: a run of `stopped` is the check at work, and one of `unproven` mostly senders that " +
				"nobody knows. What agents send is in `crewlet.email.tries`.",
		},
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
		{
			Name: EmailStepDuration, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: []string{"step"},
			Shows: "How long this mail server took to take an email one step further, by the kind of " +
				"`step`. `agents` hands an agent an email, or tells it of one of its own. That one " +
				"waits for nobody outside, so where it gets slower the email log or the event stream " +
				"does, and an agent hears late of what came for it. `checks` has a model look at an " +
				"email that an agent wrote, and `deliveries` tries once to hand one to the other mail " +
				"server, which may take its time over the answer: 15 minutes at most.",
		},
		{
			Name: EmailTries, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"outcome"},
			Shows: "Tries to deliver an email, by what each came to: `delivered`, `refused` (the other " +
				"mail server will not take it), `later` (it may, and is tried again), `unsure` (it " +
				"had all of the email and gave no answer, so it may get it twice), `unfit` (no server " +
				"takes it as it is written, which is a fault in Crewlet) or `broke_off` (this machine " +
				"or a stop ended the try, and nobody has the email). Many `refused` or `later` with few " +
				"`delivered` are other mail servers that trust this one little: `crewlet email status` " +
				"says whether the DNS entries stand.",
		},
		{
			Name: EmailWaiting, Kind: KindGauge, Unit: UnitCount,
			Attributes: []string{"step"},
			Shows: "Emails that wait for a `step` (`agents`, `checks`, `deliveries`) that is due and " +
				"that this mail server could take, or whose last one failed here, as it finds them once " +
				"a minute, 1000 at most. What waits for a paused agent, for a later try, behind another " +
				"email to the same domain or for a receiver whose mail server is slow is none of them. " +
				"Where no mail server's tests let it work on emails, each that is meant to says what would " +
				"be due to it. Where the mail server's name leads to one that works on emails, one that it " +
				"has left counts no `deliveries`. All mail servers count the same emails: read the largest " +
				"number, and never the sum. It is about 0 while everything goes; the `email_not_sent` alarm fires " +
				"where one has waited for 30 minutes.",
		},
		{
			Name: EmailChecks, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"direction", "word"},
			Shows: "Checks of an email by a model, by `direction` (`in`, `out`) and by the `word` " +
				"they came to: `fine`, `spam` or `attack` for one that came in, `send`, `stop` or a " +
				"rewrite with its reason for one that wants to leave. Where there is none it says " +
				"why, and that email waits: `silent` (the model works and gave none of the words), " +
				"`late`, `crowded` (every slot of its entry was taken), `limited` (its usage limit), " +
				"`signed_out`, `missing` (its program can't be started on this node), `failed`, " +
				"`over_budget`, `budget_unread` (the coordination store did not answer), `unread` (what " +
				"was written before in the conversation can't be read) or `off`. A run of any of these is " +
				"email that stands still: `crewlet email status` says what to do.",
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
