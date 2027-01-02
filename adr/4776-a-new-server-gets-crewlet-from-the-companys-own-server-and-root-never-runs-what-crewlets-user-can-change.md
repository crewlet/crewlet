# ADR-4776: A new server gets Crewlet from the company's own server, and root never runs what Crewlet's user can change

- **Status:** accepted
- **Authority:** `internal/nodeprogram`
- **Enforced-by:**
  - `internal/nodeprogram.TestANodeGivesWhatItRuns`
  - `internal/nodeprogram.TestOnlyAProgramOfLinuxIsGiven`
  - `internal/nodeprogram.TestTheLineIsAsLongAsItHasToBe`
  - `internal/nodeprogram.TestALineOverHTTPRunsNoOtherScript`
  - `internal/nodeprogram.TestOnlyWhatTheCompanyRunsIsRun`
  - `internal/nodeprogram.TestAsRootCrewletGetsAUserOfItsOwn`
  - `internal/nodeprogram.TestHalfAScriptDoesNothing`
  - `internal/nodeprogram.TestAReleaseThatWouldNotStartTakesNoPlace`
  - `internal/engine.TestALineInstallsWhatThisNodeRuns`
  - `internal/engine.TestAServerTooSmallForTheAgentsHearsSoAsItAsks`
  - `internal/api.TestANewServerGetsCrewletFromTheCompany`
  - `internal/api.TestAFewProgramsAreSentAtOnce`
- **Tag-status:** unreleased

## The decision

A server joins with a code (ADR-4754), and had to have Crewlet first, in the release that the
others run. Somebody installed that by hand, and had to have the machine start it.

Now the line that the dashboard shows does both. It runs a script that the company's own server
gives.

- **The program is the one that the answering node runs.** So a new server has the company's
  release, also where nobody published it, and needs no other address than the dashboard's. It
  is for machines of that node's system and processor alone. Any other installs Crewlet by
  itself, and joins with the same code.
- **The line vouches for the script, and the script for the programs.** The script holds the
  SHA-256 of each program. Over https it comes as it was sent. Over http the line holds the
  script's own SHA-256, which the dashboard showed to the person who pasted it.
- **A program is given to who has a code, and the script to anybody.** The script says where the
  dashboard is and what the programs' sums are, which is no secret. A few programs are sent at
  once, since each keeps a core busy while it is compressed.
- **An ordinary user is enough.** Everything is in one directory of theirs, and their own systemd
  runs it, also while they are signed out.
- **Run as root, as by a cloud provider's start-up script, the script makes the user `crewlet`.**
  That user gets, keeps and runs everything. Root writes one unit for systemd, and runs no file
  that `crewlet` could have written: agents run as that user, and one could otherwise become root.
  For the same reason root makes only what lies in a directory of its own, and nothing below that,
  where `crewlet` may have put a link.
- **As root, the programs are in `/opt/crewlet` and the data in `/var/lib/crewlet`.** SELinux, as
  Fedora has it, lets systemd start no program under `/var`.
- **A machine with too little memory for the company's agents is turned away as it asks**, by the
  floors that every node holds itself to. Once let in, it would have the company's keys, and
  refuse to start.
- **Run again, it does what is left.** It is also how a server comes to the release that the
  company runs by then. The new program is asked first whether it starts with the server's
  settings, as a node asks the one that it is to restart into.

## Why the obvious alternatives are wrong

- **Fetch a release from GitHub.** A company may run a build that is no release, and its servers
  may have no way out but to the dashboard. And the new server would have to be told which one.
- **Have the program set up its own service**, by a command that runs as root. Root would then run
  a file that Crewlet's user owns. And what it does to the machine could not be read before it is
  run, as the script can.
- **Give a package for each system.** It needs root everywhere, and one more thing to build, sign
  and serve for each release.
- **Trust the script over http.** Whoever stands in between would have a program of theirs run on
  the new machine, and ask for the company's keys with the code in the line.
