# Alarms

Every condition the engine raises about itself, what it means, and what to do
about it.

## How an alarm reaches you

An alarm reaches you four ways, and they are the same table evaluated once: a
`crewlet.alarm.active{kind}` gauge your collector scrapes, a named `WARN`
line when it starts and another when it clears, carrying how long it was up,
a count on the node's health envelope (`GET /health` and the
dashboard's health push carry `alarms: {count, worst, worst_title}`, where
`worst` is the alarm that has been firing longest and `worst_title` its
title), and the fleet view: each node says which alarms fire on it and when
each was raised, and `GET /fleet` lists them on the node's row, and an alarm
about one model, tool server or other node once for the fleet, under its name
(`alarms`, each with its `title` and `person`), so one read covers every node.
And it wakes the agents that may read the
deployment's health: each time an alarm fires or clears on a node (a restart
is neither: a node keeps the alarms it had up and says only what changed while
it was down, and an alarm about a model, an MCP server or another node stands
until a stopping or booting node has read what it is judged from, such as the
live tool listings), every agent seat whose role carries `health_tools` is
notified once and pointed at `fleet_health` for what is firing now (see
[Alarm wakes](../concepts/event-system.md#alarm-wakes)).
Nothing has to be polled for any of them: every data node evaluates the whole
table on its own position heartbeat, every 10s, and again the moment
the measurements it takes every 15m (each log's daily intake, the store's
connection-pool waits) land, so an alarm whose threshold is 1m is raised
within a beat of passing it.

A node without `data` (a satellite, or an operator's seat pod) runs no
state log, so it evaluates the alarms it measures of itself alone, on a loop of
its own every 10s, and they reach every surface above from that node. The
generated part of [Every alarm](#every-alarm) lists the alarms such a node judges
itself. The data nodes judge every other alarm.

The log line is the one to read first. It carries the measurement that raised
the alarm, in the units of the thing measured, and the remedy from the table
below.

Every alarm the API answers, and the administrators' notice it raises, also
carries a `title` and a `person` sentence: what is wrong, what it
affects and what to do, in words for a company owner rather than an operator,
the same each time its kind fires. The dashboard shows those; `detail` and
`remedy` stay the operator's.

## An alarm that comes back

An alarm raised again within 30m of clearing is a new `alarm_raised` line,
carrying `first_raised`, and a new wake, but the same run: the fleet view
and the health count date it from that first raise, and so does the
administrators' notice once it has stood that long, so a condition that keeps
coming back reaches a person as one that never cleared.

## An alarm that stays

An alarm that has stood for 10m, or that halts work, is a finding of the
[Advisor's](../guides/advisor.md#what-it-lists), with a fix Crewlet can prepare:
one for the whole fleet, or one for each model, tool server or node it is about.
One whose own words say all there is to know is told and not found. The errors an
alarm explains are put down to it rather than found beside it, while it stands
and for 1h 5m after it clears. The generated part of [Every alarm](#every-alarm)
lists the alarms that halt work, those whose words say it all, and those that
explain errors.

An alarm about a data log's size, its reads or its cleanup stands as it was while
the log's stream can't be read, as when it has no leader: a log that nobody
answers for is no emptier. That this node no longer gets anything from the log is
`log_stopped`. Every other alarm that is judged by something the node has to ask for
stands too while that doesn't answer, as `backup_age` does while the backups can't be read.
It isn't raised then either, unless what did answer is enough for it: one server that is
down is told though another's sign-in can't be read. Only `volume_low` is raised by the
failure itself, since a volume nobody can measure may be full.

`crewlet retention status` names what the node couldn't read and the alarms judged by it.
After a minute of that `alarms_unjudged` is raised, or after 16 for what is asked only every
quarter hour.

## Every alarm

An alarm that fires on a healthy node is a defect in this table, not a
threshold for an operator to tune: each one fires at the number that already
decides something: the grace that takes a copy out of service, the grace
that stops a node serving a copy it cannot decode, the budget a caller was
promised, the replay window a log's ceiling was sized to hold.

A seat whose token window is spent is NOT an alarm, because nothing is wrong
with the node: the ceiling is doing what it was set to do. Its mail is parked
on its inbox until the window turns over or a revision raises the ceiling.
The `seat_budget_parked` line names the window and when it resets, and
the budgets surfaces show the refusing window (see
[The budget park](../concepts/agent-runtime.md#the-budget-park)).

<!-- crewlet reference alarms -->
The table is generated from the engine's catalogue: the docs site shows it here,
and `crewlet reference alarms` prints it for the version you run.
