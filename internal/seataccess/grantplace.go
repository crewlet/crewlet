package seataccess

// IntegrationsPage is the dashboard's page of everything the company works in, as its
// sidebar names it. A sentence that sends a person to it, or to anything on it, takes
// the words from this file, so a page that moves is renamed in one line.
const IntegrationsPage = "Company › Integrations"

// AnyGrantPlace is [GrantPlace] for a sentence about no integration in particular.
const AnyGrantPlace = IntegrationsPage + ", then the integration's Agents tab"

// ConnectionPlace is where a person finds the integration of that name, as its card
// has it ([KindNameIn]).
func ConnectionPlace(name string) string { return IntegrationsPage + " › " + name }

// GrantPlace is where an administrator sets a seat's grant on lane, as a
// sentence names the dashboard's path to it: the integration's own card, then
// its Agents tab.
func GrantPlace(lane Lane) string { return GrantPlaceAt(KindName(lane.Kind())) }

// GrantPlaceAt is [GrantPlace] for the integration of that name.
func GrantPlaceAt(name string) string { return ConnectionPlace(name) + " › Agents" }
