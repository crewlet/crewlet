package executor

// HermesHome is the box home's `.hermes`, where Hermes keeps its home by
// default, pinned as HERMES_HOME, so the box's own configuration, skills,
// plugins and memories load as a person's session loads them.
func (p Paths) HermesHome() string { return p.Home + "/.hermes" }

// HermesRunHome is where the run's gateway, session store and plugins stand: a
// link to [Paths.HermesHome], or, where that leads out of the box, a home
// of the box's own, KEPT BETWEEN RUNS ([hermesOwnHome]).
func (p Paths) HermesRunHome() string { return p.WorkDir() + "/hermes-home" }

// HermesReleaseHome is the Hermes home a read of the release asks `hermes
// --version` in, in place of the run's ([hermesReleaseRead]): made anew by each
// read and removed by it.
func (p Paths) HermesReleaseHome() string { return p.WorkDir() + "/hermes-release" }

// HermesReleaseSaid is the error stream of the read's last command
// ([hermesReleaseRead]), which says why a box's Hermes names no release.
func (p Paths) HermesReleaseSaid() string { return p.WorkDir() + "/hermes-release.err" }

// HermesStateDB is Hermes's session store, the SQLite database a session lives
// in ([hermesCarry]).
func (p Paths) HermesStateDB() string { return p.HermesRunHome() + "/state.db" }

// HermesErrorLog is where Hermes logs its warnings, a server it gave up among them.
func (p Paths) HermesErrorLog() string { return p.HermesRunHome() + "/logs/errors.log" }

// HermesGatewayPID is the file Hermes's gateway keeps in [Paths.HermesRunHome]
// while it runs, a JSON object naming its pid ([hermesStopGateway]).
func (p Paths) HermesGatewayPID() string { return p.HermesRunHome() + "/gateway.pid" }

// HermesSkills is the skill root under [Paths.HermesHome] Hermes lists every
// `<dir>/SKILL.md` of, beside the box's own skills; a run's skills are
// written there as it is launched ([writeRunSkills]).
func (p Paths) HermesSkills() string { return p.HermesHome() + "/skills" }

// HermesPlugin is where the run's script installs the runner's plugin
// ([hermesPluginFiles]), a user plugin Hermes loads in its gateway.
func (p Paths) HermesPlugin() string { return p.HermesRunHome() + "/plugins/" + hermesPluginName }

// HermesManaged is the directory a Hermes run names as HERMES_MANAGED_DIR: the
// box's own managed scope with the run's keys over it ([hermesInstallOverlay]),
// merged over the box's configuration per leaf, so the run's MCP servers and
// web denial reach Hermes and the box's configuration stays as it is. Under
// WorkDir, so a `git clean` cannot take it.
func (p Paths) HermesManaged() string { return p.WorkDir() + "/hermes-managed" }

// HermesOverlay is the overlay Hermes reads ([Paths.HermesManaged]); the
// session gate writes the one the run starts with.
func (p Paths) HermesOverlay() string { return p.HermesManaged() + "/config.yaml" }

// HermesRunStart is where the box's last launch began in its session store:
// the session and the store's newest message id before it, so its notes are
// confirmed off its own rows alone ([Hermes.notesHeld]).
func (p Paths) HermesRunStart() string { return p.WorkDir() + "/hermes-run-start" }

// HermesManagedEnv is the box's managed `.env`, copied beside the overlay.
func (p Paths) HermesManagedEnv() string { return p.HermesManaged() + "/.env" }

// HermesLastWord is what the box's Hermes home last said of the settings the run's
// overlay states too, which a save of Hermes's drops from its config.yaml (the carry
// script's last_word): KEPT BETWEEN RUNS, outside that file, which is a person's.
func (p Paths) HermesLastWord() string { return p.WorkDir() + "/hermes-last-word.json" }

// HermesStated names the settings the run's overlay states and the home's config.yaml
// held none of at the launch: what the run's end, or the clear after a run that was
// killed, may take out of that file again ([hermesTidy]).
func (p Paths) HermesStated() string { return p.WorkDir() + "/hermes-stated.json" }

// HermesProviderSaid holds the provider the run's launch names for its own model
// (`--provider`), empty where it names none: said by the box, whose settings decide it
// (the carry script's Calls), as the overlay is written.
func (p Paths) HermesProviderSaid() string { return p.WorkDir() + "/hermes-provider-said" }

// HermesOverlayStaged is the overlay WriteConfig writes for the session the run
// was asked to work in, and HermesOverlayFresh the same wired to a session of
// the run's own ([sandbox.RunRequest.FreshWiring]).
func (p Paths) HermesOverlayStaged() string { return p.WorkDir() + "/hermes-overlay.yaml" }

// HermesOverlayFresh is [Paths.HermesOverlayStaged] wired to the fresh session.
func (p Paths) HermesOverlayFresh() string { return p.WorkDir() + "/hermes-overlay-fresh.yaml" }

// HermesStage is where WriteConfig stages what the script installs into the
// Hermes home once the release is known to be one the runner drives: the
// plugin ([hermesInstall]).
func (p Paths) HermesStage() string { return p.WorkDir() + "/hermes-stage" }

// HermesPluginConfig is the plugin's settings for the run: the record and
// route files and the skills' digests, no secret ([hermesPluginSettings]).
func (p Paths) HermesPluginConfig() string { return p.WorkDir() + "/hermes-plugin.json" }

// HermesRecord is the file the plugin appends one line to for every response
// Hermes's model gives ([hermesRequestEvent]): its usage, model, stop and
// window.
func (p Paths) HermesRecord() string { return p.WorkDir() + "/hermes-requests.jsonl" }

// HermesWaits is the file the run's plugin writes a line to as Hermes begins to wait for
// an address on the way to a model, and one as it goes on ([hermesWaits]).
func (p Paths) HermesWaits() string { return p.WorkDir() + "/hermes-waits.jsonl" }

// HermesWaitsAdded is how many lines of [Paths.HermesWaits] are in the stream.
func (p Paths) HermesWaitsAdded() string { return p.HermesWaits() + ".added" }

// HermesOpenRequests is the file the run's plugin holds [unansweredMark] in while
// a model request of the run's has no answer, [noneSentMark] until its first turn or
// request, and nothing otherwise.
func (p Paths) HermesOpenRequests() string { return p.WorkDir() + "/hermes-open-requests" }

// HermesNotesURL is the file holding the job's notes route for the plugin, read
// at each poll: the route carries the job's token, so it never reaches argv
// nor any environment.
func (p Paths) HermesNotesURL() string { return p.WorkDir() + "/hermes-notes-url" }

// HermesNotesURLFresh is [Paths.HermesNotesURL] under the job's other bridge
// token, for a session the run's script starts of its own.
func (p Paths) HermesNotesURLFresh() string { return p.WorkDir() + "/hermes-notes-url-fresh" }

// HermesSkillsURL is the file holding the job's skill-load route for the
// plugin, read as [Paths.HermesNotesURL] is.
func (p Paths) HermesSkillsURL() string { return p.WorkDir() + "/hermes-skills-url" }

// HermesSkillsURLFresh is [Paths.HermesSkillsURL] under the job's other token.
func (p Paths) HermesSkillsURLFresh() string { return p.WorkDir() + "/hermes-skills-url-fresh" }

// HermesBrief is the brief as the run's script keeps it, so a relaunch after
// Hermes asks for a lost turn to be discarded hands the same words again.
func (p Paths) HermesBrief() string { return p.WorkDir() + "/hermes-brief.md" }

// HermesStderr is where the Hermes client's error stream goes while it runs:
// its first line names the session Hermes stored the run under
// ([hermesStoredLine]); a failed run's error stream ends with its tail.
func (p Paths) HermesStderr() string { return p.WorkDir() + "/hermes-stderr" }

// HermesSessions is the box's own index of the sessions it holds: one line per
// session, `<runner's id> <Hermes's stored id>`, written once Hermes names it.
func (p Paths) HermesSessions() string { return p.WorkDir() + "/hermes-sessions" }

// HermesPolicy is the launch a session was created under, the policy Hermes
// freezes with it ([hermesPolicy]), one file per session the box holds.
func (p Paths) HermesPolicy(session string) string { return p.WorkDir() + "/hermes-policy-" + session }

// HermesCarry is the session reader and writer the run's script runs under
// Hermes's own interpreter ([hermesCarryRun]), written at every launch.
func (p Paths) HermesCarry() string { return p.WorkDir() + "/hermes-carry.py" }

// HermesProviders is the script that asks Hermes whose the names in its settings are
// ([Hermes.providerIDs]).
func (p Paths) HermesProviders() string { return p.WorkDir() + "/hermes-providers.py" }

// HermesRecordRead is where a confirm of the run's notes has the carry script
// dump the session's record to read it back ([Hermes.notesHeld]).
func (p Paths) HermesRecordRead() string { return p.WorkDir() + "/hermes-record-read.jsonl" }

// HermesCarryErrors is where the carry script's error stream goes, which a
// failed pack's error names.
func (p Paths) HermesCarryErrors() string { return p.WorkDir() + "/hermes-carry.err" }

// HermesSearched is what the carry script's search did with each of the seat's
// other sessions a run was handed ([hermesSearched]): taken, kept from an
// earlier run, removed, or not taken and why.
func (p Paths) HermesSearched() string { return p.WorkDir() + "/hermes-searched" }

// HermesSearchedHeld names what the store holds of the seat's other sessions,
// each archive's name, digest and session ids ([hermesSearched]): KEPT BETWEEN
// RUNS, as the store is, so a run reconciles the store against it in place.
func (p Paths) HermesSearchedHeld() string { return p.WorkDir() + "/hermes-searched-held" }

// HermesNoteHelper is the note helper a Hermes run writes at every launch
// ([writeNoteHelper]): its gate runs hermes-peek and checkout-launch, and
// its plugin hermes-peek and hermes-nested after each of the main loop's tool
// calls ([Hermes.checkoutHome]).
func (p Paths) HermesNoteHelper() string { return p.WorkDir() + "/hermes-notehelper" }

// HermesCheckouts is the run's checkout state ([Hermes.checkoutHome]): the
// checkouts handed, the lock, the gate and the nested adapter's config,
// remade by every run.
func (p Paths) HermesCheckouts() string { return p.WorkDir() + "/hermes-checkouts" }

// HermesCheckoutLaunch is the run's checkout-launch config ([hermesCheckouts]).
func (p Paths) HermesCheckoutLaunch() string { return p.WorkDir() + "/hermes-checkout-launch.json" }

// HermesCheckoutSections is where checkout-launch writes the checkouts'
// sections, which the script adds to the run's system prompt
// ([hermesSystemWithCheckouts]).
func (p Paths) HermesCheckoutSections() string { return p.WorkDir() + "/hermes-checkout-sections.md" }

// HermesCheckoutSkillsCopied lists, a name a line, the skills a run copied
// into [Paths.HermesSkills], so the next run's gate removes them.
func (p Paths) HermesCheckoutSkillsCopied() string {
	return p.WorkDir() + "/hermes-checkout-skills-copied"
}

// HermesSystem is the system prompt a run launches and renews its session
// with: the run's own ([Paths.System]) and its checkouts' sections.
func (p Paths) HermesSystem() string { return p.WorkDir() + "/hermes-system.md" }

// HermesHeld is where the plugin of a held run says what its agent left running
// (hermes_plugin.py's _Held), a lock beside it, `.lock`, held while its gateway
// lives; HermesOwn, the lines of each turn Hermes opened of its own, as the
// client streams a turn; and HermesPrompt names the file of the prompt the
// script has open, until the turn it opened takes it, and then says that the
// client that gave it has left ([hermesClientLeft]).
func (p Paths) HermesHeld() string { return p.WorkDir() + "/hermes-held.json" }

// HermesOwn is [Paths.HermesHeld]'s own turns.
func (p Paths) HermesOwn() string { return p.WorkDir() + "/hermes-own-turns.jsonl" }

// HermesPrompt is [Paths.HermesHeld]'s open prompt.
func (p Paths) HermesPrompt() string { return p.WorkDir() + "/hermes-prompt" }

// HermesWord is what hermes-hold last answered a held run's script,
// HermesNote what the engine last had it say to its agent, and HermesEnding the
// mark that the script is stopping the gateway itself ([hermesHeldRun]).
func (p Paths) HermesWord() string { return p.WorkDir() + "/hermes-word" }

// HermesNote is [Paths.HermesWord]'s note.
func (p Paths) HermesNote() string { return p.WorkDir() + "/hermes-note.md" }

// HermesNotePipe is what the client on a note writes its stream into, which the
// script reads ([hermesHeldRun]).
func (p Paths) HermesNotePipe() string { return p.WorkDir() + "/hermes-note.pipe" }

// HermesOwnAdded is how many lines of [Paths.HermesOwn] are in the stream.
func (p Paths) HermesOwnAdded() string { return p.HermesOwn() + ".added" }

// HermesEnding is [Paths.HermesWord]'s mark.
func (p Paths) HermesEnding() string { return p.WorkDir() + "/hermes-ending" }
