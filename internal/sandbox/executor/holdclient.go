package executor

import (
	_ "embed"
	"time"
)

// holdClient is the hold client a run's own node script asks the engine
// through (hold_client.mjs): one copy for every such script, OpenCode's plugin,
// Kimi's driver, Qwen Code's helper, and Pi's and Copilot's extensions, written
// beside the script that imports it under [holdClientFile], since an import names
// a file beside its importer.
//
//go:embed hold_client.mjs
var holdClient []byte

// holdClientFile is the name the hold client is written under, as its
// importers' `./hold_client.mjs` names it.
const holdClientFile = "hold_client.mjs"

// HoldClient is [holdClient] beside the scripts in the work directory that
// import it (Kimi's driver, Qwen Code's helper).
func (p Paths) HoldClient() string { return p.WorkDir() + "/" + holdClientFile }

// holdSettings is a run's hold route as its script hands it to the hold client:
// the route, the note helper it asks through (its hold-stdio adapter) and the
// record of its tries ([Paths.HoldTries]). The route names the run's token, as
// the notes route beside it does: it reaches the helper in its environment
// alone. UnheardMs is [holdUnheard].
type holdSettings struct {
	URL       string `json:"url"`
	Helper    string `json:"helper"`
	Tries     string `json:"tries"`
	UnheardMs int64  `json:"unheardMs"`
}

// holdUnheard is how long the engine's note may go unheard, neither in front of
// the main agent nor waiting behind a turn its harness holds it for, before it
// counts as not given and the engine says it again (hold_client.mjs's
// unheardClock): a minute, where Kimi opened a queued note's turn 5 ms after
// the turn before it ended (measured on 2.7.2).
const holdUnheard = time.Minute

// holdSettingsOf is route's [holdSettings] for a script asking through the note
// helper at helper, nil for no route.
func holdSettingsOf(route, helper string, paths Paths) *holdSettings {
	if route == "" {
		return nil
	}
	return &holdSettings{URL: route, Helper: helper, Tries: paths.HoldTries(), UnheardMs: holdUnheard.Milliseconds()}
}
