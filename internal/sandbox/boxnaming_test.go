package sandbox

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// namingRig is a [sealingNode] with t2's box evicted, sealed and asked a name for, which the
// log did not answer.
type namingRig struct {
	*coordRig
	logbook  *conversationLog
	provider *sealingProvider
	store    *keptStore
	meter    *keptMeterSpy
	m        *Manager
	sealed   *sealedLog
	kept     KeptBox
	ended    executorkeep.TurnRow
}

var errNoAnswer = errors.New("no answer")

// newNamingRig is a [namingRig] whose name landed, or did not.
//
//fixedwait:bubble
func newNamingRig(t *testing.T, landed bool) *namingRig {
	t.Helper()
	r := &namingRig{}
	r.coordRig, r.logbook, r.provider, r.store, r.meter, r.m, r.sealed = sealingNode(t, 32<<30)
	r.kept, r.ended = keptFor(t, r.coordRig, r.m, r.logbook, "t2", r.logbook.endedTurn(t, "b1", "s-base", "b1's"))
	r.sealed.set(func(l *sealedLog) {
		l.nameErr, l.namingErr, l.nameLands = errNoAnswer, errNoAnswer, landed
		l.minted = r.now // BY THE CLOCK that judges whether the name may still land.
	})
	evict(t, r.coordRig)
	return r
}

// answers has the log answer again.
func (r *namingRig) answers() {
	r.sealed.set(func(l *sealedLog) { l.nameErr, l.namingErr = nil, nil })
}

// watchNames runs the node's watch once the seals' rest is over, and the seals it asks for.
//
//fixedwait:bubble
func (r *namingRig) watchNames(t *testing.T) {
	t.Helper()
	time.Sleep(KeptWatchEvery)
	r.coordinator.WatchKept(t.Context())
	sealAll(t, r.coordinator)
}

// standing fails t unless t2's box stands, its record closed to every take and saying what it
// is named, at what it takes of the disk.
func (r *namingRig) standing(t *testing.T, when string) {
	t.Helper()
	now, ok := r.store.record(r.kept.Box)
	if !ok || !now.naming() || now.waiting() || now.Gone != executorkeep.BoxEvicted || now.Bytes != r.kept.Bytes {
		t.Fatalf("%s the record is %+v (%v), want it being named, %d bytes", when, now, ok, r.kept.Bytes)
	}
	if slices.Contains(r.provider.KilledIDs(), r.kept.Box) {
		t.Fatalf("%s the box is deleted, and nobody knows whether its archive is named", when)
	}
	box := HostBox{SandboxID: r.kept.Box, TurnID: "t2", Placement: Direct}
	if keeps, err := r.coordinator.KeepsBox(t.Context(), r.m, box, PendingRun{}); err != nil || !keeps {
		t.Fatalf("%s the node's sweep may delete the box: %v, %v", when, keeps, err)
	}
}

// archived fails t unless t2's box is its archive's alone: deleted, its record gone.
func (r *namingRig) archived(t *testing.T, when string) {
	t.Helper()
	if now, ok := r.store.record(r.kept.Box); ok || !slices.Contains(r.provider.KilledIDs(), r.kept.Box) {
		t.Fatalf("%s the box's record is %+v (%v), want the box and its record gone", when, now, ok)
	}
}

// lead reads t2's box as its next turn's lead.
func (r *namingRig) lead(t *testing.T) (KeptBox, bool, error) {
	t.Helper()
	return r.coordinator.KeptBoxOf(t.Context(), "t2", "node-a", HomeReader{Cells: r.m.Placements()})
}

// A SEALED BOX STANDS UNTIL THE LOG HAS SAID WHAT CAME OF ITS NAME, landed or not: its work is
// in the box and in an object nobody may ever find. The node asks again at the seals' own pace,
// for the same object, never sealed twice, and a restart in between asks on from the record.
// Named, the box is deleted and its next turn restores it.
//
// Mutations, each red: delete the box at a name not answered; seal it again; forget the name
// at a restart; ask while the seals rest; drop its bytes from its record; leave it to the
// node's sweep.
func TestASealedBoxStandsUntilItsNameIsAnswered(t *testing.T) {
	t.Parallel()
	for name, landed := range map[string]bool{"landed, its answer lost": true, "never landed": false} {
		for restarts, restarted := range map[string]bool{"": false, ", the node restarted": true} {
			t.Run(name+restarts, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					r := newNamingRig(t, landed)
					r.standing(t, "as the log is silent")
					asked := r.sealed.names
					r.coordinator.WatchKept(t.Context())
					if sealAll(t, r.coordinator); r.sealed.names != asked {
						t.Error("the name was asked again while the seals rest")
					}
					r.watchNames(t)
					if r.standing(t, "after a second silence"); r.sealed.names != asked+1 {
						t.Errorf("a pass asked the name %d times, want once", r.sealed.names-asked)
					}
					if restarted {
						kept := &r.coordinator.kept
						kept.mu.Lock()
						clear(kept.sealing)
						clear(kept.unsealed)
						kept.sealFailed, kept.sealFailing = time.Time{}, time.Time{}
						kept.mu.Unlock()
					}
					r.answers()
					r.watchNames(t)
					r.archived(t, "once the log answers")
					if len(r.sealed.objects) != 1 {
						t.Errorf("the box was sealed %d times, want once", len(r.sealed.objects))
					}
					row, named := r.sealed.row("t2")
					if !named {
						t.Fatal("the log names no box of t2")
					}
					restoringTurn(t, r.coordRig, r.m, r.logbook, "t3", r.ended, &row, nil)
					if from := r.provider.restoredFrom(r.get("t3").SandboxID); from != "home of "+r.kept.Box {
						t.Errorf("the next turn's box was restored from %q, want the sealed one", from)
					}
				})
			})
		}
	}
}

// WHAT CAME OF A NAME DECIDES THE BOX, whatever the ask itself was answered. Named, or named
// and gone since, the box is deleted: restored elsewhere meanwhile, it would be a second copy
// of the work. Never to land, nobody continues it. What the log cannot say, or may still take,
// leaves it as it is.
//
// Mutations, each red: read a name whose row is gone as one that never landed; read one the
// ledger cannot vouch for as either; open the box at the first "not named".
func TestWhatCameOfANameDecidesTheBox(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		landed, stands bool
		since          func(l *sealedLog)
	}{
		"named":                           {landed: true, since: func(*sealedLog) {}},
		"restored elsewhere and released": {landed: true, since: func(l *sealedLog) { delete(l.rows, "t2") }},
		"another box of the turn named": {since: func(l *sealedLog) {
			l.rows["t2"] = executorkeep.BoxArchiveRow{Turn: "t2", Object: objstore.Object{Key: objstore.KeyAt(time.Now())}}
		}},
		"not named yet":           {stands: true, since: func(*sealedLog) {}},
		"past the ledger's reach": {stands: true, since: func(l *sealedLog) { l.lost = true }},
		"the read refused":        {landed: true, stands: true, since: func(l *sealedLog) { l.namingErr = errNoAnswer }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newNamingRig(t, tc.landed)
				r.sealed.set(func(l *sealedLog) {
					l.namingErr = nil
					tc.since(l)
				})
				if r.watchNames(t); tc.stands {
					r.standing(t, name)
				} else {
					r.archived(t, name)
				}
			})
		})
	}
}

// A BOX OPENS AGAIN ONLY ONCE ITS NAME CAN NO LONGER LAND: past the time an object may be
// named in, with a ledger that says it never was. Its conversation then goes on in it.
//
// Mutations, each red: open it a minute sooner; open it on a ledger that no longer reaches
// back to the name; open one whose record a later build wrote; never open it.
func TestABoxOpensAgainOnlyOnceItsNameCanNoLongerLand(t *testing.T) {
	t.Parallel()
	const over = objstore.RecordWithin + 2*objstore.AssumedClockSkew
	for name, tc := range map[string]struct {
		after time.Duration
		lost  bool
		later bool
		opens bool
	}{
		"a minute before":                 {after: over - time.Minute},
		"a minute past":                   {after: over + time.Minute, opens: true},
		"past, the ledger's reach passed": {after: over + time.Minute, lost: true},
		"past, a later build's record":    {after: over + time.Minute, later: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newNamingRig(t, false)
				r.sealed.set(func(l *sealedLog) { l.namingErr, l.lost = nil, tc.lost })
				named, _ := r.store.record(r.kept.Box)
				if tc.later {
					named.Version = keptRecordVersion + 1
					if err := r.store.Keep(t.Context(), named); err != nil {
						t.Fatal(err)
					}
				}
				r.now = named.Naming.Row.Object.Key.Minted().Add(tc.after)
				r.watchNames(t)
				if !tc.opens {
					r.standing(t, name)
					return
				}
				if now, ok := r.store.record(r.kept.Box); !ok || !now.waiting() || now.naming() {
					t.Fatalf("the record is %+v (%v), want the box waiting again", now, ok)
				}
				restoringTurn(t, r.coordRig, r.m, r.logbook, "t3", r.ended, nil, nil)
				if got := r.get("t3").SandboxID; got != r.kept.Box {
					t.Errorf("the next turn ran in %s, want the box opened again, %s", got, r.kept.Box)
				}
			})
		})
	}
}

// A NEXT TURN WAITS FOR A BOX WHOSE NAME IS OPEN, on the node that keeps it: neither the box nor
// its archive may be taken yet, and a new one would leave the work behind. Its lead asks the log
// at once, whatever the sealer is at, so the turn goes on the moment the log answers. One
// whose messages cannot wait starts in a new box, told that the box was not reached.
//
// Mutations, each red: tell the box lost; take it in place; hold up the turn that must start;
// leave the ask to the sealer.
func TestANextTurnWaitsForABoxWhoseNameIsOpen(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newNamingRig(t, true)
		_, found, err := r.lead(t)
		if unread, ok := errors.AsType[*HomeUnread](err); found || !ok || !unread.Sealed || unread.Over {
			t.Fatalf("the lead read %v, %v; want a sealed box not known of", found, err)
		}
		if away := r.coordinator.SealedAway(t.Context(), "swe", "t2"); away == nil {
			t.Error("a launch is said worth a try while the name is open")
		}
		req := continuingBase("t3", frozenReadOf(r.logbook, r.ended))
		req.Session = runnerWroteFor(t, req.Base, false, true, nil)
		req.Session.HomeUnread, _ = errors.AsType[*HomeUnread](err)
		if _, err = r.coordinator.Launch(t.Context(), r.m, req); !errors.Is(err, ErrSealedWaits) {
			t.Fatalf("the launch = %v, want its message to wait", err)
		}
		r.standing(t, "after a launch that waits")

		// READ BEFORE THE NAME, which the record then holds.
		req.Session.HomeUnread = nil
		if _, err = r.coordinator.Launch(t.Context(), r.m, req); !errors.Is(err, ErrSealedWaits) {
			t.Fatalf("a launch whose lead was read before = %v, want its message to wait", err)
		}
		req.Session.Unmoved = executorkeep.BoxUnanswered
		if _, err = r.coordinator.Launch(t.Context(), r.m, req); err != nil {
			t.Fatalf("a launch that waited as long as it may = %v, want its job started", err)
		}
		if got := r.get("t3").SandboxID; got == r.kept.Box || r.provider.restoredFrom(got) != "" {
			t.Errorf("it ran in %s, restored from %q; want a new box", got, r.provider.restoredFrom(got))
		}
		if said := r.meter.said(); said[len(said)-1] != "fresh/unanswered" {
			t.Errorf("the box was counted %v, want fresh/unanswered last", said)
		}
		r.standing(t, "beside a new box")

		r.answers()
		if _, found, err = r.lead(t); found || err != nil {
			t.Fatalf("the lead read %v, %v once the log answers; want the box its archive's", found, err)
		}
		r.archived(t, "once a lead asked")
		if away := r.coordinator.SealedAway(t.Context(), "swe", "t2"); away != nil {
			t.Errorf("the box is away for %v once it is named", away)
		}
	})
}

// ANOTHER NODE'S ASK FOR A BOX WHOSE NAME IS OPEN IS ANSWERED LATER, never that the box is
// gone, which would have its turn start without the work; and with the archive once the log
// says that it names it.
//
// Mutation: answer from the record's end, or without asking the log.
func TestAnAskForABoxWhoseNameIsOpenIsAnsweredLater(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newNamingRig(t, false)
		if reply := r.coordinator.SealAsked(t.Context(), askOf(r.kept, nil)); reply.Code != BoxArchiveLater {
			t.Fatalf("the ask was answered %+v, want later", reply)
		}
		r.standing(t, "after an ask")
		r.answers()
		reply := r.coordinator.SealAsked(t.Context(), askOf(r.kept, nil))
		if row, named := r.sealed.row("t2"); reply.Code != BoxArchiveSealed || !named || reply.Object != row.Object.Key.String() {
			t.Fatalf("the ask was answered %+v, want sealed as the log's %+v", reply, row)
		}
		r.archived(t, "once asked")
	})
}

// A RECORD THAT COULD NOT BE CLOSED NAMES NOTHING: written or not, the box is not deleted, and
// it is named only from a record that says so.
//
// Mutations, each red: name the box all the same; delete it.
func TestARecordThatCannotBeClosedNamesNothing(t *testing.T) {
	t.Parallel()
	for name, written := range map[string]bool{"before the disk": false, "after it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				store.failKeep = func() (bool, error) { return written, errors.New("input/output error") }
				evict(t, rig)
				if sealed.names != 0 || slices.Contains(provider.KilledIDs(), kept.Box) {
					t.Fatalf("the name was asked %d times, killed %v; want neither", sealed.names, provider.KilledIDs())
				}
				if now, _ := store.record(kept.Box); now.naming() != written || !now.onNode() {
					t.Fatalf("the record is %+v, want it being named: %v", now, written)
				}
				store.failKeep = nil
				r := &namingRig{coordRig: rig, provider: provider, store: store, kept: kept}
				if r.watchNames(t); !written {
					evict(t, rig)
				}
				r.archived(t, "once its record can be written")
				if _, named := sealed.row("t2"); !named {
					t.Error("the box is deleted, and the log names no archive of it")
				}
			})
		})
	}
}

// A BOX BEING NAMED TAKES ITS ROOM, since it stands on the disk: it counts toward the node's
// budget and the alarm of seals put off, the node's or a budget somebody set alike. That one is
// never passed for it: two minutes on, the box goes, and an archive the log took all the same
// is what its next turn finds, no record left to say it is lost.
//
// Mutations, each red: count it as gone; leave it out of the alarm, or have a pass within the
// budget clear it; keep it past a budget somebody set; leave a record of the loss.
func TestABoxBeingNamedTakesItsRoom(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		restarted := newNamingRig(t, true)
		restarted.coordinator.noSealWaits() // AS A NEW PROCESS STARTS, with no eviction behind it
		if restarted.watchNames(t); restarted.coordinator.SealsPutOff().Boxes != 1 {
			t.Error("the box is asked for by the node's watch, and the alarm leaves it out")
		}
		r := newNamingRig(t, true)
		c := r.coordinator
		put := c.SealsPutOff()
		if put.Boxes != 1 || put.Seat != "swe" {
			t.Errorf("the seals put off are %+v, want the box being named", put)
		}
		if c.roomFor(t.Context(), r.m, c.diskKeeperOf(Direct), 0); c.SealsPutOff().Boxes != 1 {
			t.Error("a pass within the budget cleared the alarm while the box is still being named")
		}
		r.m.keptOutageBytes = new(c.keptBudget())
		if c.roomFor(t.Context(), r.m, c.diskKeeperOf(Direct), c.keptBudget()-r.kept.Bytes+1); len(c.sealing()) != 1 {
			t.Fatal("the box being named was not evicted for a budget its bytes pass")
		}
		began := time.Now()
		sealAll(t, c)
		if waited := time.Since(began); waited < sealTriedFor || waited > sealTriedFor+sealTriedEvery {
			t.Errorf("the box went after %v, want %v", waited, sealTriedFor)
		}
		r.archived(t, "past a budget somebody set")
		r.answers()
		if _, found, err := r.lead(t); found || err != nil {
			t.Errorf("the lead read %v, %v; want none here, so that the log is asked", found, err)
		}
		if _, named := r.sealed.row("t2"); !named {
			t.Error("the archive the log took is gone")
		}
	})
}

// A BOX PAST ITS AGE GOES, its name open or not: no turn continues in it, nor in its archive.
//
// Mutation: go on asking for the name.
func TestABoxBeingNamedGoesAtItsAge(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newNamingRig(t, false)
		r.now = r.now.Add(KeptBoxMaxAge)
		r.coordinator.WatchKept(t.Context())
		if now, _ := r.store.record(r.kept.Box); now.Gone != executorkeep.BoxAged || now.naming() ||
			!slices.Contains(r.provider.KilledIDs(), r.kept.Box) {
			t.Errorf("the record is %+v, want the box deleted for its age", now)
		}
	})
}

// A BOX BEING NAMED GOES WHERE THE COMPANY SEALS NONE any more and its bytes are needed: its record is
// closed already, which is no reason to leave it as one somebody took.
//
// Mutation: drop only a box whose record says it is there.
func TestABoxBeingNamedGoesOnceTheCompanySealsNone(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newNamingRig(t, false)
		c := r.coordinator
		r.sealed.set(func(l *sealedLog) { l.off = "the company seals no box" })
		named, _ := r.store.record(r.kept.Box)
		if left, gone := c.evictKept(t.Context(), r.m, c.diskKeeperOf(Direct), named, false); !left || !gone ||
			!slices.Contains(r.provider.KilledIDs(), r.kept.Box) {
			now, _ := r.store.record(r.kept.Box)
			t.Errorf("the box left the budget %v and the disk %v, its record %+v; want it deleted", left, gone, now)
		}
	})
}

// A BOX CLOSED TO BE NAMED SINCE IT WAS READ IS LEFT TO ITS SEAL by whatever was to drop it: the log
// may name its archive yet, and a box dropped for another reason would leave nobody to ask.
//
// Mutation: hold the record to its turn and taker alone.
func TestABoxClosedForItsNameSinceItWasReadIsLeft(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newNamingRig(t, true)
		if closed, gone := r.coordinator.dropAsRead(t.Context(), r.m, r.kept, executorkeep.BoxMismatch); closed || gone {
			t.Errorf("the drop closed its record %v and deleted it %v, want neither", closed, gone)
		}
		r.standing(t, "after a drop off the record it had before")
	})
}

// A BOX BEING NAMED IS NEVER BOTH TAKEN AND RESTORED, NOR NEITHER, whatever the log did with its
// name and whoever asks next: its next turn on the node or on another, before the log answers
// or after. While it is silent the turn waits; then the work is in one place, and there.
//
// Mutation: delete the box at a name not answered, or let a take have it, and one of these is
// red.
func TestABoxBeingNamedIsNeverBothTakenAndRestored(t *testing.T) {
	t.Parallel()
	for name, landed := range map[string]bool{"landed": true, "not landed": false} {
		for who, here := range map[string]bool{"the node's": true, "another's": false} {
			for when, silent := range map[string]bool{"in the silence": true, "after it": false} {
				t.Run(name+", "+who+" next turn "+when, func(t *testing.T) {
					t.Parallel()
					inBubble(t, func(t *testing.T) {
						r := newNamingRig(t, landed)
						next := func() (waits bool) {
							if !here {
								return r.coordinator.SealAsked(t.Context(), askOf(r.kept, nil)).Code == BoxArchiveLater
							}
							_, found, err := r.lead(t)
							if found {
								t.Error("the box is a turn's to take while its archive may be named")
							}
							return err != nil
						}
						if silent && !next() {
							t.Error("the next turn does not wait while the log is silent")
						}
						r.answers()
						if next() {
							t.Error("the next turn waits though the log answers")
						}
						_, named := r.sealed.row("t2")
						_, recorded := r.store.record(r.kept.Box)
						if killed := slices.Contains(r.provider.KilledIDs(), r.kept.Box); !named || recorded || !killed {
							t.Errorf("the archive is named %v, the box recorded %v and deleted %v; want its archive alone",
								named, recorded, killed)
						}
					})
				})
			}
		}
	}
}

// A NAME OUTLIVES THE PROCESS THAT ASKED IT, whole: what is asked again is the row and the
// budget the box was sealed under. And a build that knows no name reads a box that is gone.
//
// Mutation: leave a field of the row out of the record, or its end beside the name.
func TestANameIsReadBackWhole(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	box := KeptBox{Box: "b", Turn: "t2", Bytes: 7}.sealNamed(SealName{Budget: 9, Row: executorkeep.BoxArchiveRow{
		Handle: "swe", Turn: "t2", ConversationKey: "chat:D1", Object: objstore.Object{Key: objstore.KeyAt(at), Size: 3},
		Base: executorkeep.BoxBaseDelta, BaseKey: "k", ImageID: "i", Harness: "h", Cell: "container", Setup: "s",
		BoxSince: at, LeftOut: []string{"repo/.env"}, LeftOutMore: 2, MemoryLaunch: "m"}})
	raw, err := json.Marshal(box)
	if err != nil {
		t.Fatal(err)
	}
	var back KeptBox
	if err = json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(back.Naming, box.Naming) || back.Bytes != 7 {
		t.Errorf("the record reads back %+v (%v), want %+v", back.Naming, err, box.Naming)
	}
	var older struct{ Gone executorkeep.BoxLoss }
	if err = json.Unmarshal(raw, &older); err != nil || older.Gone != executorkeep.BoxEvicted {
		t.Errorf("a build that knows no name reads %+v (%v), want a box that is gone", older, err)
	}
}

// A BOX WHOSE NAME IS OPEN IS NOT SEALED AGAIN, by an eviction that listed it as waiting
// before its record said so either: the first archive may be restored elsewhere, and the
// second would be a copy of the same work.
//
// Mutation: seal from the record the eviction listed.
func TestAnEvictionThatReadTheBoxBeforeItsNameSealsItNoMore(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newNamingRig(t, true)
		c := r.coordinator
		c.evictKept(t.Context(), r.m, c.diskKeeperOf(Direct), r.kept, false)
		sealAll(t, c)
		r.standing(t, "after a second eviction")
		if len(r.sealed.objects) != 1 {
			t.Errorf("the box was sealed %d times, want once", len(r.sealed.objects))
		}
	})
}
