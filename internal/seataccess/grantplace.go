package seataccess

import "github.com/crewlet/crewlet/internal/words"

// AnyGrantPlace is [GrantPlace] for a sentence about no integration in particular.
const AnyGrantPlace = words.IntegrationsPage + ", then the integration's Agents tab"

// ConnectionPlace is where a person finds the integration of that name, as its card
// has it ([KindNameIn]).
func ConnectionPlace(name string) string { return words.IntegrationsPage + " › " + name }

// GrantPlace is where an administrator sets a seat's grant on lane, as a
// sentence names the dashboard's path to it: the integration's own card, then
// its Agents tab.
func GrantPlace(lane Lane) string { return GrantPlaceAt(KindName(lane.Kind())) }

// GrantPlaceAt is [GrantPlace] for the integration of that name.
func GrantPlaceAt(name string) string { return ConnectionPlace(name) + " › Agents" }
