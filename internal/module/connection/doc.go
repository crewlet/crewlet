// Package connection is a module as the rest of the engine meets it: the form that
// connects it, the test of what somebody typed, and the pass that keeps the
// connection working.
//
// # Said in the words the engine has
//
// A module's definition is told here as every built-in integration is: a
// [setup.Requirement] for each question, a [setup.Verdict] for Test and an
// [integration.Finding] for what is wrong. So a module has the same page, the
// same checks in the background and the same status as an integration the engine
// was built with, and neither the API nor the dashboard asks which it has.
//
// Where the app is what the company keeps its code at or talks on, the connection is that
// part of the engine too, under the interface the engine's own have there ([CodeHost],
// [Chat]).
//
// # Where a value is
//
// The company's answers are in its document, a secret as the ${NAME} it is
// sealed under. Three kinds of value never are, and are read by the name
// [module.SecretName] derives for them: what the engine makes, what a check's
// answer brings, and an agent's own secrets.
//
// # What the engine makes, it makes once
//
// A secret of the engine's making is pasted into the vendor's page by a person,
// so a second one would break what works. The pass makes one only where the
// store holds none, in one step of the store's own, and never replaces it.
// It does so before anything else and whatever is still missing, since the
// vendor's page often needs it before it shows the key the form asks for.
//
// # The webhooks that a program registers
//
// The company's is seen to with the company's own check, and each agent's by the sync of the
// agents, once the accounts are as the document has them ([seataccess.Finisher]). Only that
// sync may seal an agent's values, and an agent somebody turns on has its webhook at once,
// where a round of its own would come with the next pass. A look that changes nothing asks
// about them all too, or what a pass told of one would be gone after it.
package connection
