package executor

import _ "embed"

// holdClient is the hold client a run's own node script asks the engine
// through (hold_client.mjs): one copy for every such script, OpenCode's plugin
// and Kimi's driver, written beside the script that imports it under
// [holdClientFile], since an import names a file beside its importer.
//
//go:embed hold_client.mjs
var holdClient []byte

// holdClientFile is the name the hold client is written under, as its
// importers' `./hold_client.mjs` names it.
const holdClientFile = "hold_client.mjs"

// HoldClient is [holdClient] beside the scripts in the work directory that
// import it (Kimi's driver).
func (p Paths) HoldClient() string { return p.WorkDir() + "/" + holdClientFile }
