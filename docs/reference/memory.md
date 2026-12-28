# Memory lines

What a node keeps its memory for, line by line, and what nodes of ordinary sizes
keep.

## How a node divides its memory

A node reads its memory as it boots: the least of the machine's and every cgroup
limit above its process. It keeps a **line** of it for each thing it must be able
to hold at once, and one running seats' boxes or serving Gitlet is refused at
boot, naming the shortfall, where the lines it cannot do without are past it. The
ones for [modules' programs](../getting-started/configuration.md#a-modules-program),
for [Ask Crewlet's box](../guides/assistant.md#its-box) and for the
[agents' email](../concepts/email.md) are not among those: a node too small for one
keeps none, and one too small for email's takes no email. A node that started before
the company had email keeps email's line from its next start on.
What a line is for decides whether it counts against the Go runtime's own limit
([The engine's memory limit](../guides/deployment.md#the-engines-memory-limit)):
the executor's pools, the answers in flight, the serving share and the engine's
share are the engine's heap, and the rest is held outside it.

The lines are kept in an order. First the floors: every line at the least the
node runs with. Then, on a Gitlet node, its git lanes. Then what is left goes to
more readings, sets of stage buffers and restores, one of each in turn, and what
those leave to the boxes or to Gitlet: its serving share, then its background
work. So a node's lanes are the same whatever it keeps past its floors.
[The boxes' line](../guides/deployment.md#the-boxes-line) and
[Gitlet's memory](../concepts/gitlet.md#the-cache-on-a-gitlet-node) say why each
is there and what gives way for it.

## How to read the tables

The figures are this version's own, computed by the functions a node sizes itself
with. The other pages name a line and link here rather than repeat its figure.

A shape in a table is an example, not a list of what is supported: find the
nearest one below yours. A node logs its own division as it boots:
`engine_memory_limit`, `code_git_ready`, `engine_live_advances` and
`engine_box_restores`.

Beside the checks of an email, none of these lines counts a harness call that the
engine makes on its host outside a box, nor a build a run starts
([When the host runs out of memory](../guides/deployment.md#when-the-host-runs-out-of-memory)).

## Every line

<!-- crewlet reference memory -->
The tables are generated from what a node sizes itself with: the docs site shows
them here, and `crewlet reference memory` prints them for the version you run.
