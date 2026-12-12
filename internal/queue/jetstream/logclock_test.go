package jetstream

import "testing"

// THE LOG'S CLOCK IS THE ONE ITS RECORDS ARE STAMPED ON (ADR-0210): read
// before an append it is no later than the record's stored instant, and read
// after it no earlier, so a cutoff on that clock orders against every stamp
// as the stamps order among themselves.
//
// Mutation: answer the reading node's time.Now shifted an hour, and this is red.
func TestTheLogsClockIsTheOneItsRecordsAreStampedOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	spec := probeDomain()
	log, err := domainQueue(t, spec).DomainLog(ctx, spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	before, err := log.Clock(ctx)
	if err != nil {
		t.Fatalf("read the log's clock: %v", err)
	}
	seq, _, err := log.Append(ctx, "crewlet.probe.log.clock", "", nil, []byte(`{}`))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	_, _, stored, ok, err := log.At(ctx, seq)
	if err != nil || !ok {
		t.Fatalf("read the record back: held %v, %v", ok, err)
	}
	after, err := log.Clock(ctx)
	if err != nil {
		t.Fatalf("read the log's clock again: %v", err)
	}
	//fixedwait:stated three readings of the one stream leader's clock, the subject itself
	if stored.Before(before) || after.Before(stored) {
		t.Fatalf("the log's clock read %v then %v around a record stamped %v: not the clock "+
			"its records are stamped on", before, after, stored)
	}
}
