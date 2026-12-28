package nodeshape

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	modulehost "github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// The roles the shapes run: every one (an unset node.roles), every one but
// seats, every one but Gitlet, and seats alone.
var (
	everyRole     = []string(nil)
	withoutSeats  = []string{"data", "ingress", "workers", "gitlet"}
	withoutGitlet = []string{"data", "ingress", "seats"}
	seatsAlone    = []string{"seats"}
)

const (
	mebi = int64(1) << 20
	gibi = int64(1) << 30
)

// shape is a node as the reference sizes one.
type shape struct {
	roles []string
	// maxConcurrent is node.max_concurrent, 0 its default.
	maxConcurrent int
	objects       config.ObjectBackend
	cores         int
	memory        int64
	// runs are its company's runs on its host, none where its boxes are on
	// Kubernetes.
	runs []config.HostRun
	// pod is whether its engine runs in a pod, which has no parent process.
	pod bool
}

// budget is what s's memory lines are computed from.
func (s shape) budget() nodebudget.Node {
	boot := &config.Bootstrap{}
	boot.Node.Roles, boot.Node.MaxConcurrent, boot.Store.Objects.Backend = s.roles, s.maxConcurrent, s.objects
	n := Node(boot.Profile(""), boot, s.cores)
	n.Runs, n.Parent = s.runs, !s.pod
	return n
}

// divide is how s, a Gitlet node at its default lanes, divides its memory.
func (s shape) divide() Division {
	d, err := Divide(s.budget(), config.Gitlet{}, s.memory, s.cores)
	if err != nil { // a negative setting or an unread memory, and s states neither
		panic(fmt.Sprintf("nodeshape: a node of %d bytes on %d cores sizes no lanes: %v", s.memory, s.cores, err))
	}
	return d
}

func (s shape) seats() bool { return s.budget().Work.Boxes }

// on is s with its objects on backend.
func (s shape) on(backend config.ObjectBackend) shape { s.objects = backend; return s }

// row is s as a table's first two cells: its memory, its cores, and seats.
func (s shape) row() string {
	seats := "no"
	if s.seats() {
		seats = "yes"
	}
	return fmt.Sprintf("| %s, %s | %s |", size(s.memory), words.Count(s.cores, "core", "cores"), seats)
}

// gitletShapes are the Gitlet nodes the reference sizes: gitproc.CoreMemory for
// each of one, two, four and eight cores, with seats and without, those running
// seats past one core given their stores' rebuilds and the page cache's share of
// them too, to the GiB; and the smallest one refused without seats.
func gitletShapes() []shape {
	shapes := []shape{{roles: withoutSeats, cores: 1, memory: gibi}}
	rebuilds := shape{roles: everyRole, cores: 1}.budget().Of(0, 0).Rebuild
	rebuilds = (rebuilds*pageCacheParts()/(pageCacheParts()-1) + gibi - 1) / gibi * gibi
	for _, cores := range []int{1, 2, 4, 8} {
		memory := int64(cores) * gitproc.CoreMemory
		with := shape{roles: everyRole, cores: cores, memory: memory}
		if cores > 1 {
			with.memory += rebuilds
		}
		shapes = append(shapes, shape{roles: withoutSeats, cores: cores, memory: memory}, with)
	}
	return shapes
}

// MemoryReference renders the generated part of docs/reference/memory.md: every
// line a node keeps of its memory, the figures the lines are made of, and what
// nodes of ordinary shapes keep. Each term is set in bold where it is defined,
// which is what the pages under docs/ link it by.
//
// COMPUTED BY WHAT THE NODE CALLS, never typed in, and by no figure of the
// machine it runs on (the package doc).
func MemoryReference() string {
	var b strings.Builder
	b.WriteString("### The lines\n\n")
	writeLines(&b)
	b.WriteString("\n### What the lines are made of\n\n")
	writeTerms(&b)
	b.WriteString("\n### Gitlet nodes at their default lanes\n\n")
	writeGitletNodes(&b)
	b.WriteString("\n### What a Gitlet node's background budget holds\n\n")
	writeBackground(&b)
	b.WriteString("\n### Gitlet beside boxes on the node's host\n\n")
	writeBesideBoxes(&b)
	b.WriteString("\n### The least memory of a node running boxes\n\n")
	writeLeast(&b)
	b.WriteString("\n### The least memory of a mail server\n\n")
	writeMailServers(&b)
	b.WriteString("\n### The page cache by memory\n\n")
	writePageCache(&b)
	b.WriteString("\n### The readings by memory\n\n")
	writeReadings(&b)
	return b.String()
}

// writeLines is every line of a node's budget: nodebudget.Lines' fields and
// Gitlet's three shares.
func writeLines(b *strings.Builder) {
	pools := func(roles []string) string { return mib(shape{roles: roles}.budget().Of(0, 0).Runtime) }
	table(b, []string{"Line", "What it is for", "Figure", "Nodes that keep it"}, [][]string{
		{"**Executor's pools**", "What the engine's own work holds at its worst: transcript reads, the object " +
			"store's buffers, its backups' copies where it makes them and, with seats, collecting and reading its " +
			"boxes' runs. Half again is kept for the heap's room, and the tenth the memory limit leaves",
			fmt.Sprintf("%s with seats and %s without, serving ingress at the default `node.max_concurrent` on "+
				"the `nats` object store, before what the memory adds past its floors", pools(everyRole), pools(withoutSeats)), "every one"},
		{"**Answers in flight**", "The node's answer budget, " + size(queue.AnswerBudgetBytes) + ", with the " +
			"memory limit's tenth", mib(nodebudget.AnswersLine), "every one"},
		{"**Page cache**", "The store's, shared by the connections of its files",
			fmt.Sprintf("one part in %d of the memory, from %s to %s a connection", pageCacheParts(),
				size(store.PageCacheShare(0, 1)), size(store.PageCacheShare(1<<50, 1))), "every one"},
		{"**Stores' rebuilds**", "The processes that rebuild kept sessions' SQLite stores, which share it",
			mib(shape{roles: everyRole}.budget().Of(0, 0).Rebuild), "running seats"},
		{"**Parent process**", "What `crewlet run` stays as beside the engine it starts",
			mib(engineparent.Memory), "every one but a pod, whose engine runs alone (`crewlet engine`)"},
		{"**Modules' programs**", "The processes that run what modules bring as programs, which share it: a program " +
			"used less recently makes room for another", fmt.Sprintf("one part in %d of the memory, from %s to %s",
			modulehost.MemoryParts, mib(modulehost.MemoryOf(0)), mib(modulehost.MemoryOf(1<<50))), "whose company had a module with a program as " +
			"it started, and room for this beside what it cannot do without"},
		{"**Ask Crewlet's box**", "The container that Ask Crewlet answers a question from. A second question at the " +
			"same moment takes room of the boxes' line that no run holds, or is answered without a container",
			mib(nodebudget.AssistantBox), "running seats and serving ingress, whose company had Ask Crewlet answer from " +
				"a container when it started, and room for this beside what it cannot do without"},
		{"**Agents' email**", "The processes that [agents' email](../concepts/email.md) is opened in and carried by, as much as " +
			"they may take, and the programs of the two models that check it",
			fmt.Sprintf("%s, and one program at one turn for each check that the two models have a slot for, %s in Claude Code",
				mib(mailserver.Memory()), mib(oneTurn("claude-code"))), "that can be a mail server, whose company had email on " +
				"when it started, and room for this beside what it cannot do without. Without room it takes no email"},
		{"**Read lane**", "Gitlet's git processes answering reads", mib(gitproc.ReadMemory) + " a read slot",
			"serving Gitlet"},
		{"**Transfers**", "Gitlet's clones, fetches and pushes", "a transfer's memory for each at once",
			"serving Gitlet"},
		{"**Serving share**", "The broker, the engine's own heap and the store past its page cache",
			fmt.Sprintf("%s for each core the memory past every line but Gitlet's own three backs at %s, less "+
				"what the background's floor needs of it (the three are the transfers, this share and the "+
				"background budget)", mib(cache.ServingMemoryPerCore), size(gitproc.CoreMemory)),
			"serving Gitlet"},
		{"**Background budget**", "Gitlet's indexing, compaction and publication", "the rest, never under the " +
			"background's floor", "serving Gitlet"},
		{"**Engine's share**", "What the serving share is for", mib(cache.ServingMemoryPerCore),
			"keeping a boxes' line and serving no Gitlet"},
		{"**Boxes' line**", "The harness runs of its boxes", "the rest, never under one run",
			"whose company's boxes run on its machine"},
	})
}

// writeTerms is the figures behind the lines.
func writeTerms(b *strings.Builder) {
	line := func(pool int64) string { return mib(pool * 10 / 9) }
	pool := func(w executor.NodeWork) int64 { return w.MemoryPools(0) - executor.NodeWork{}.MemoryPools(0) }
	buffers := func(backend config.ObjectBackend) string {
		held := ObjectBuffers(config.StoreObjects{Backend: backend})
		return fmt.Sprintf("%s of the line on `%s`, holding %s", line(pool(executor.NodeWork{ObjectBuffers: held})),
			backend, tenth(held))
	}
	boxes := executor.NodeWork{Boxes: true, Turns: 1}
	turns, people := boxes, boxes
	turns.Turns++
	people.PersonReads = true
	// What people's reads take on a node running seats is past its seats' own.
	reads := pool(executor.NodeWork{PersonReads: true})
	seatReads := reads - (pool(people) - pool(boxes))
	b.WriteString("A figure \"of the line\" is what the term adds to the executor's pools, its heap's room and the " +
		"limit's tenth included.\n\n")
	table(b, []string{"Term", "What it is", "Figure"}, [][]string{
		{"**Transcript reads**", "The reads of seats' sessions the node answers at once: people's and its seats' on one " +
			"serving ingress, its seats' alone on one running seats without it",
			line(reads) + " of the line serving ingress, " + line(seatReads) + " without"},
		{"**Object store's buffers**", "What uploads, reads and served downloads hold at once",
			buffers(config.ObjectBackendNATS) + "; " + buffers(config.ObjectBackendS3)},
		{"**Backups' copies**", "What a node holds of its own backup on the way to the bucket `backup.offsite` names",
			fmt.Sprintf("%s of the line, holding %s", line(pool(executor.NodeWork{ObjectBuffers: s3obj.OneUploadBytes})),
				tenth(s3obj.OneUploadBytes))},
		{"**Turn's reads**", "Collecting and reading the runs of one more turn at once",
			tenth((pool(turns)-pool(boxes))*10/9) + " of the line"},
		{"**Readings' floor**", fmt.Sprintf("One reading of a run at its bound, %s, and one typical, %s",
			tenth(executor.ReadingAtBoundBytes()), hundredth(executor.ReadingTypicalBytes)),
			fmt.Sprintf("%s of the line, holding %s", mib(nodebudget.ReadingsFloorLine()),
				tenth(executor.ReadingsFloorBytes()))},
		{"**Further reading**", "One more typical reading, past the floors",
			line(executor.ReadingPoolBytes(executor.ReadingTypicalBytes)) + " of the line"},
		{"**Set of stage buffers**", "What one live reading redacts through: one in the floors, more past them",
			line(executor.LiveAdvancePoolBytes()) + " of the line"},
		{"**Seal and first restore**", "Of a kept box, where the objects are in a bucket",
			mib(nodebudget.ArchivesFloorLine()) + " of the line"},
		{"**Further restore**", "One more sealed box restored at once, past the floors",
			line(executor.RestorePoolBytes()) + " of the line"},
		{"**Transfer's memory**", "What a node keeps for each transfer it admits at once, whatever it serves",
			mib(gitproc.TransferMemory)},
		{"**Core's memory**", "What backs one core of Gitlet's shape", size(gitproc.CoreMemory)},
		{"**Default transfers**", "An unset `gitlet.max_transfers`", fmt.Sprintf("%d a read slot, no more than "+
			"one for each %s left by the floors of every line but the transfers, the serving share and the background "+
			"budget, and at least one", gitproc.TransfersPerProcess, size(gitproc.TransferShare))},
		{"**Background's floor**", fmt.Sprintf("One compaction of a repository of %s objects at the default limits",
			spaced(cache.FloorObjects)), mib(cache.MaintenanceFloor())},
	})
}

// writeGitletNodes is the division of each of [gitletShapes], and what s3's
// buffers and seals change of it.
func writeGitletNodes(b *strings.Builder) {
	b.WriteString("In MiB, rounded, on the `nats` object store:\n\n")
	b.WriteString("| Node | Seats | Executor's pools | Answers in flight | Page cache | Stores' rebuilds | Parent process " +
		"| Read lane | Transfers | Most `gitlet.max_transfers` | Serving share | Background budget | Largest repository " +
		"maintained (objects) |\n" + rule(13))
	var boots []shape
	for _, s := range gitletShapes() {
		d := s.divide()
		most, largest := "none", fmt.Sprintf("refused at boot, %s short", mib(d.Short()))
		if d.Short() <= 0 {
			boots = append(boots, s)
			most, largest = strconv.FormatInt(d.MostTransfers(), 10), "about "+spaced(maintained(d.Background)/1000*1000)
		}
		fmt.Fprintf(b, "%s %s | %s | %s | %s | %s | %s | %d | %s | %s | %s | %s |\n", s.row(), whole(d.Lines.Runtime),
			whole(d.Lines.Answers), whole(d.Lines.PageCache), whole(d.Lines.Rebuild), whole(d.Lines.Parent),
			whole(d.Lines.ReadLane), d.Lanes.Transfers, most, whole(d.Serving), whole(d.Background), largest)
	}
	b.WriteString("\nOn the `s3` object store, whose buffers are larger and where a node running seats also seals " +
		"and restores boxes, the same nodes' transfers:\n\n| Node | Seats | Transfers | Most " +
		"`gitlet.max_transfers` |\n" + rule(4))
	for _, s := range boots {
		d := s.on(config.ObjectBackendS3).divide()
		most := "none"
		if d.Short() <= 0 {
			most = strconv.FormatInt(d.MostTransfers(), 10)
		}
		fmt.Fprintf(b, "%s %d | %s |\n", s.row(), d.Lanes.Transfers, most)
	}
	wide := shape{roles: withoutSeats, cores: 64, memory: 8 * gibi}
	d := wide.divide()
	fmt.Fprintf(b, "\nA node with more cores than its memory backs runs as the smaller node its memory makes it: "+
		"with %d cores and %s, without seats, it runs %d read slots and %s, not %d and %d.\n",
		wide.cores, size(wide.memory), d.Lanes.Reads,
		words.Count(int(d.Lanes.Transfers), "transfer", "transfers"), wide.cores,
		gitproc.TransfersPerProcess*wide.cores)
	fmt.Fprintf(b, "\nAt %s a core and the default `node.max_concurrent`, a node running seats beside Gitlet boots "+
		"from %s. The transcript reads every Gitlet node keeps cost a node of that memory a core %s.\n",
		size(gitproc.CoreMemory), size(seatsBesideGitlet()), atMostTransfers(transcriptReadsCost()))
}

// seatsBesideGitlet is the least memory, at gitproc.CoreMemory a core, that a
// node running every role boots at.
func seatsBesideGitlet() int64 {
	for cores := 1; ; cores++ {
		s := shape{roles: everyRole, cores: cores, memory: int64(cores) * gitproc.CoreMemory}
		if s.divide().Short() <= 0 {
			return s.memory
		}
	}
}

// transcriptReadsCost is the most transfers the transcript reads' pool costs a
// node of gitproc.CoreMemory a core, with seats or without.
func transcriptReadsCost() int {
	cost := int64(0)
	for _, cores := range []int{1, 2, 4, 8} {
		for _, roles := range [][]string{everyRole, withoutSeats} {
			s := shape{roles: roles, cores: cores, memory: int64(cores) * gitproc.CoreMemory}
			without := s.budget()
			without.Work.PersonReads = false
			d, err := Divide(without, config.Gitlet{}, s.memory, cores)
			if err != nil {
				panic(fmt.Sprintf("nodeshape: a node of %d cores sizes no lanes: %v", cores, err))
			}
			cost = max(cost, d.Lanes.Transfers-s.divide().Lanes.Transfers)
		}
	}
	return int(cost)
}

// atMostTransfers is a cost of at most n transfers in words.
func atMostTransfers(n int) string {
	if n == 0 {
		return "no transfer"
	}
	return "at most " + words.Count(n, "transfer", "transfers")
}

// maintained is the largest repository, in objects, whose maintenance budget
// holds at the default limits.
func maintained(budget int64) int64 {
	return largestWithin(budget, func(objects int64) int64 {
		charge, err := cache.PlacementCharge(objects, gitlet.DefaultLimits())
		if err != nil {
			panic(fmt.Sprintf("nodeshape: a repository of %d objects has no charge: %v", objects, err))
		}
		return charge
	})
}

// largestWithin is the largest n whose charge is within budget, zero where none's is.
func largestWithin(budget int64, charge func(int64) int64) int64 {
	lo, hi := int64(0), budget+1
	for hi-lo > 1 {
		if mid := lo + (hi-lo)/2; charge(mid) <= budget {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// writeBackground is the largest repository each booting node writes a bitmap
// of, and an index without one, a clone of the whole beside each.
func writeBackground(b *strings.Builder) {
	b.WriteString("The largest repository a node writes a bitmap of, and indexes without one, each with room for a " +
		"clone of the whole repository beside it:\n\n| Node | Seats | Background budget | Bitmap (objects) | Index " +
		"without one (objects) |\n" + rule(5))
	shapes := append(gitletShapes(), shape{roles: withoutSeats, cores: 4, memory: 16 * gibi},
		shape{roles: withoutSeats, cores: 16, memory: 96 * gibi})
	for _, s := range shapes {
		d := s.divide()
		if d.Short() > 0 {
			continue
		}
		bitmap := d.Background / (cache.BitmapBytesPerObject + gitproc.TransferBytesPerObject)
		index := (d.Background - cache.IndexBaseBytes) / (cache.IndexBytesPerObject + gitproc.TransferBytesPerObject)
		fmt.Fprintf(b, "%s %s | %s | %s |\n", s.row(), mib(d.Background), upTo(bitmap), upTo(index))
	}
}

// claudeDirect is Claude Code's run in a `direct` box, the reference's example
// of a run on the node's own machine.
var claudeDirect = []config.HostRun{{Harness: "claude-code", Cell: config.PlacementDirect}}

// writeBesideBoxes is what a node running every role leaves Gitlet once its
// company's boxes run on its host.
func writeBesideBoxes(b *strings.Builder) {
	run, _ := nodebudget.Node{Work: executor.NodeWork{Boxes: true}, Runs: claudeDirect}.BoxFloor()
	fmt.Fprintf(b, "With Claude Code's runs in `direct` boxes, %s each:\n\n"+
		"| Node | Seats | Boxes' line | Left to Gitlet | Transfers |\n"+rule(5), mib(run))
	for _, s := range []shape{{cores: 4, memory: 12 * gibi}, {cores: 4, memory: 16 * gibi}, {cores: 8, memory: 32 * gibi}} {
		s.runs = claudeDirect
		d := s.divide()
		fmt.Fprintf(b, "%s %s | %s | %d |\n", s.row(), mib(d.Lines.Boxes), mib(s.memory-d.Lines.Kept()),
			d.Lanes.Transfers)
	}
}

// writeLeast is the least memory a node running seats boots at while its boxes are
// on Kubernetes, on up to store.MinReaderConns cores.
func writeLeast(b *strings.Builder) {
	fmt.Fprintf(b, "For a node serving no Gitlet whose boxes are on Kubernetes, on up to %d cores. On `s3` it "+
		"also seals and restores its kept boxes:\n\n| Node | On `nats` | On `s3` |\n"+rule(3), store.MinReaderConns)
	for _, row := range []struct {
		says string
		shape
	}{
		{"`data`, `ingress` and `seats` at the default `node.max_concurrent`", shape{roles: withoutGitlet, pod: true}},
		{"`seats` alone at `node.max_concurrent` 8", shape{roles: seatsAlone, maxConcurrent: 8, pod: true}},
	} {
		fmt.Fprintf(b, "| %s | %s | %s |\n", row.says, mib(leastHolding(row.budget())),
			mib(leastHolding(row.on(config.ObjectBackendS3).budget())))
	}
}

// leastHolding is the least memory, to the mebibyte, that holds n's lines at
// their floors, serving no Gitlet.
func leastHolding(n nodebudget.Node) int64 {
	return leastMemory(func(memory int64) bool { return n.Of(memory, 0).Kept() <= memory })
}

// leastMemory is the least memory, to the mebibyte, that is enough.
func leastMemory(enough func(int64) bool) int64 {
	lo, hi := int64(0), int64(1)
	for !enough(hi * mebi) {
		lo, hi = hi, 2*hi
	}
	for hi-lo > 1 {
		if mid := lo + (hi-lo)/2; enough(mid * mebi) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi * mebi
}

// writeMailServers is the least memory with which a node takes its agents' email, alone and
// beside everything else but Gitlet, at one, two and four checks of each model at once.
func writeMailServers(b *strings.Builder) {
	fmt.Fprintf(b, "For a node serving no Gitlet, on up to %d cores, whose emails two models in Claude Code check, by how many "+
		"each may check at once (`max_concurrent`, %d where it is unset). One with less starts all the same and takes no email:\n\n"+
		"| Node | 1 at once | 2 at once | 4 at once |\n"+rule(4), store.MinReaderConns, (&config.LLMProvider{}).Concurrency())
	everything := []string{"data", "ingress", "mail", "seats", "workers"}
	inPod := shape{roles: everything, pod: true}
	for _, row := range []struct {
		says string
		shape
	}{
		{"`data` and `mail`", shape{roles: []string{"data", "mail"}}},
		// Never in `direct` ones, which email is refused beside ([config.Company.ValidateEmail]).
		{"`data`, `ingress`, `mail`, `seats` and `workers`, Claude Code's runs in `container` boxes",
			shape{roles: everything, runs: []config.HostRun{{Harness: "claude-code", Cell: config.PlacementContainer}}}},
		{"The same roles in a pod, with every run in a `kubernetes` box", inPod},
		{"That one with its files on `s3`", inPod.on(config.ObjectBackendS3)},
	} {
		fmt.Fprintf(b, "| %s |", row.says)
		for _, slots := range []int64{1, 2, 4} {
			n := row.budget()
			n.Email = mailserver.Memory() + 2*slots*oneTurn("claude-code")
			fmt.Fprintf(b, " %s |", mib(leastMemory(n.Holds)))
		}
		b.WriteString("\n")
	}
}

// oneTurn is what a run of harness holds at one turn, as measured.
func oneTurn(harness string) int64 {
	peak, _ := executor.ResidentPeakOf(harness)
	return peak.Base()
}

// writePageCache is a data node's page cache at each size of memory.
func writePageCache(b *strings.Builder) {
	conns := shape{roles: withoutGitlet}.budget().Conns
	fmt.Fprintf(b, "A data node on up to %d cores holds %d connections at the default readers, one of them pinned by "+
		"each of its %d state logs:\n\n| Memory | Each connection | All of them |\n"+rule(3), store.MinReaderConns,
		conns, StateLogs)
	for _, memory := range []int64{2 * gibi, 4 * gibi, 8 * gibi, 16 * gibi} {
		fmt.Fprintf(b, "| %s | %s | %s |\n", size(memory), tenth(int64(store.PageCacheKiB(memory, conns))<<10),
			mib(store.PageCacheShare(memory, conns)))
	}
}

// writeReadings is the readings' budget of a node serving no Gitlet.
func writeReadings(b *strings.Builder) {
	b.WriteString("For a node of 2 cores with `data`, `ingress` and `seats` at the defaults, serving no Gitlet:\n\n" +
		"| Boxes | Memory | Budget of the readings | Of the line | Readings | Bounded by |\n" + rule(6))
	for _, of := range []struct {
		says     string
		pod      bool
		runs     []config.HostRun
		memories []int64
	}{
		{"on Kubernetes", true, nil, []int64{7 * gibi, 8 * gibi, 16 * gibi}},
		{"`direct`, running Claude Code", false, claudeDirect, []int64{8 * gibi, 16 * gibi, 32 * gibi}},
	} {
		n := shape{roles: withoutGitlet, cores: 2, pod: of.pod, runs: of.runs}.budget()
		for _, memory := range of.memories {
			l := n.WithSets(memory, 0, 0)
			fmt.Fprintf(b, "| %s | %s | %s | %s | %d | %s |\n", of.says, size(memory), mib(l.ReadingBudget),
				mib(executor.ReadingPoolBytes(l.ReadingBudget)*10/9), l.Readings, l.ReadingsBy)
		}
	}
}

// pageCacheParts is how many parts of a node's memory its page cache is one of,
// where no connection is at its floor or its cap.
func pageCacheParts() int64 {
	const memory, conns = int64(1) << 46, 1 << 20
	return memory / store.PageCacheShare(memory, conns)
}

// table writes a Markdown table.
func table(b *strings.Builder, header []string, rows [][]string) {
	b.WriteString("| " + strings.Join(header, " | ") + " |\n" + rule(len(header)))
	for _, row := range rows {
		b.WriteString("| " + strings.Join(row, " | ") + " |\n")
	}
}

// rule is the line under a header of n cells.
func rule(n int) string { return strings.Repeat("|---", n) + "|\n" }

// whole is n bytes in whole mebibytes, rounded, and mib the same with its unit.
func whole(n int64) string { return spaced((n + mebi/2) / mebi) }
func mib(n int64) string   { return whole(n) + " MiB" }

// tenth and hundredth are n bytes in mebibytes to one place and to two.
func tenth(n int64) string     { return fmt.Sprintf("%.1f MiB", float64(n)/float64(mebi)) }
func hundredth(n int64) string { return fmt.Sprintf("%.2f MiB", float64(n)/float64(mebi)) }

// size is a node's memory, or a bound written as one: in GiB where it is whole
// ones, else in MiB.
func size(n int64) string {
	if n%gibi == 0 {
		return spaced(n/gibi) + " GiB"
	}
	return mib(n)
}

// upTo is a count of objects a memory holds, cut DOWN to two significant
// figures, since "up to" a count must be one it holds.
func upTo(n int64) string {
	unit := int64(1)
	for n/unit >= 100 {
		unit *= 10
	}
	return "up to " + spaced(n/unit*unit)
}

// spaced is n with its thousands set apart: 1 000, 860 000.
func spaced(n int64) string {
	digits := []byte(strconv.FormatInt(n, 10))
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = slices.Insert(digits, i, ' ')
	}
	return string(digits)
}
