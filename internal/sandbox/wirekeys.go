package sandbox

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/runstep"
)

// A run's record keeps what this build cannot read, at every level that grows.
// The record is read, modified and written whole by every node, so a key this
// build does not know survives only where the decode kept it: at the top in
// [PendingRun.Extra], and in each section a later build may add fields to in an
// Extra of its own, under the same rule. The log ([BridgeLog]), the handed part
// ([handedSet], [HandedSecrets]) and the leads ([leadsPart], [KeptLead]), each
// written whole, carry their own, and [RunLeftOut] the whole section it was
// read from. A section without one is extended with a key
// at the record's top instead. See the package doc, "Keys a later build adds".

// wireKeys is every wire key a struct type declares, read off its own json tags
// so a field added to the struct is known the moment it exists — a hand-kept
// list would be one more place a new field could be forgotten, and a forgotten
// one would be carried in Extra AND written from the struct.
func wireKeys(typ reflect.Type) map[string]bool {
	if known, ok := wireKeysCache.Load(typ); ok {
		return known.(map[string]bool)
	}
	keys := map[string]bool{}
	for field := range typ.Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch {
		case name == "-" || !field.IsExported():
			continue
		case name == "":
			name = field.Name
		}
		keys[name] = true
	}
	known, _ := wireKeysCache.LoadOrStore(typ, keys)
	return known.(map[string]bool)
}

// wireKeysCache holds [wireKeys]' answer per type: a record decodes a section
// per note and per bridged call, every time it is read.
var wireKeysCache sync.Map

// marshalCarrying encodes v — a section's plain twin, the same fields with none
// of its methods — and adds every key of extra the section does not declare.
//
// THE DECLARED FIELDS WIN. Extra holds only what a decode could not place in
// the struct, so a key in both can only mean a caller put it there by hand, and
// the value this build decided is the one that lands. "Declared" is what the
// struct's tags say, never what the marshal happened to emit: a field left at
// its zero value under omitempty emits nothing, and testing presence would let
// a carried key of the same name bring back the value this build just cleared.
func marshalCarrying(v any, declared map[string]bool, extra map[string]json.RawMessage) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil || len(extra) == 0 {
		return raw, err
	}
	fields := map[string]json.RawMessage{}
	if err = json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for key, value := range extra {
		if !declared[key] {
			fields[key] = value
		}
	}
	return json.Marshal(fields)
}

// unmarshalCarrying decodes raw into v — a section's plain twin — and answers
// every key of raw the section does not declare, nil where there is none. A
// null leaves v as it was and carries nothing, as encoding/json leaves a value
// that has no decoder of its own.
func unmarshalCarrying(raw []byte, v any, declared map[string]bool) (map[string]json.RawMessage, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var extra map[string]json.RawMessage
	for key, value := range fields {
		if declared[key] {
			continue
		}
		if extra == nil {
			extra = map[string]json.RawMessage{}
		}
		extra[key] = value
	}
	return extra, nil
}

// MarshalJSON writes the section with the keys a later build added to it.
func (s RunSteer) MarshalJSON() ([]byte, error) {
	type plain RunSteer
	return marshalCarrying(plain(s), wireKeys(reflect.TypeFor[RunSteer]()), s.Extra)
}

// UnmarshalJSON reads the section and keeps the keys this build does not know.
func (s *RunSteer) UnmarshalJSON(raw []byte) error {
	type plain RunSteer
	p := plain(*s)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[RunSteer]()))
	if err != nil {
		return err
	}
	*s = RunSteer(p)
	s.Extra = extra
	return nil
}

// MarshalJSON writes the note with the keys a later build added to it.
func (n RunNote) MarshalJSON() ([]byte, error) {
	type plain RunNote
	return marshalCarrying(plain(n), wireKeys(reflect.TypeFor[RunNote]()), n.Extra)
}

// UnmarshalJSON reads the note and keeps the keys this build does not know.
func (n *RunNote) UnmarshalJSON(raw []byte) error {
	type plain RunNote
	p := plain(*n)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[RunNote]()))
	if err != nil {
		return err
	}
	*n = RunNote(p)
	n.Extra = extra
	return nil
}

// MarshalJSON writes the read with the keys a later build added to it.
func (r NoteRead) MarshalJSON() ([]byte, error) {
	type plain NoteRead
	return marshalCarrying(plain(r), wireKeys(reflect.TypeFor[NoteRead]()), r.Extra)
}

// UnmarshalJSON reads the read and keeps the keys this build does not know.
func (r *NoteRead) UnmarshalJSON(raw []byte) error {
	type plain NoteRead
	p := plain(*r)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[NoteRead]()))
	if err != nil {
		return err
	}
	*r = NoteRead(p)
	r.Extra = extra
	return nil
}

// MarshalJSON writes the serve with the keys a later build added to it.
func (s HookServed) MarshalJSON() ([]byte, error) {
	type plain HookServed
	return marshalCarrying(plain(s), wireKeys(reflect.TypeFor[HookServed]()), s.Extra)
}

// UnmarshalJSON reads the serve and keeps the keys this build does not know.
func (s *HookServed) UnmarshalJSON(raw []byte) error {
	type plain HookServed
	p := plain(*s)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[HookServed]()))
	if err != nil {
		return err
	}
	*s = HookServed(p)
	s.Extra = extra
	return nil
}

// MarshalJSON writes the call with the keys a later build added to it.
func (c NoteCall) MarshalJSON() ([]byte, error) {
	type plain NoteCall
	return marshalCarrying(plain(c), wireKeys(reflect.TypeFor[NoteCall]()), c.Extra)
}

// UnmarshalJSON reads the call and keeps the keys this build does not know.
func (c *NoteCall) UnmarshalJSON(raw []byte) error {
	type plain NoteCall
	p := plain(*c)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[NoteCall]()))
	if err != nil {
		return err
	}
	*c = NoteCall(p)
	c.Extra = extra
	return nil
}

// MarshalJSON writes the late call with the keys a later build added to it.
func (c LateCall) MarshalJSON() ([]byte, error) {
	type plain LateCall
	return marshalCarrying(plain(c), wireKeys(reflect.TypeFor[LateCall]()), c.Extra)
}

// UnmarshalJSON reads the late call and keeps the keys this build does not know.
func (c *LateCall) UnmarshalJSON(raw []byte) error {
	type plain LateCall
	p := plain(*c)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[LateCall]()))
	if err != nil {
		return err
	}
	*c = LateCall(p)
	c.Extra = extra
	return nil
}

// MarshalJSON writes the wake item with the keys a later build added to it.
func (w WakeItem) MarshalJSON() ([]byte, error) {
	type plain WakeItem
	return marshalCarrying(plain(w), wireKeys(reflect.TypeFor[WakeItem]()), w.Extra)
}

// UnmarshalJSON reads the wake item and keeps the keys this build does not
// know.
func (w *WakeItem) UnmarshalJSON(raw []byte) error {
	type plain WakeItem
	p := plain(*w)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[WakeItem]()))
	if err != nil {
		return err
	}
	*w = WakeItem(p)
	w.Extra = extra
	return nil
}

// MarshalJSON writes the wake with the keys a later build added to it.
func (w SealedWake) MarshalJSON() ([]byte, error) {
	type plain SealedWake
	return marshalCarrying(plain(w), wireKeys(reflect.TypeFor[SealedWake]()), w.Extra)
}

// UnmarshalJSON reads the wake and keeps the keys this build does not know.
func (w *SealedWake) UnmarshalJSON(raw []byte) error {
	type plain SealedWake
	p := plain(*w)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[SealedWake]()))
	if err != nil {
		return err
	}
	*w = SealedWake(p)
	w.Extra = extra
	return nil
}

// MarshalJSON writes the telling with the keys a later build added to it.
func (c CallTelling) MarshalJSON() ([]byte, error) {
	type plain CallTelling
	return marshalCarrying(plain(c), wireKeys(reflect.TypeFor[CallTelling]()), c.Extra)
}

// UnmarshalJSON reads the telling and keeps the keys this build does not know.
func (c *CallTelling) UnmarshalJSON(raw []byte) error {
	type plain CallTelling
	p := plain(*c)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[CallTelling]()))
	if err != nil {
		return err
	}
	*c = CallTelling(p)
	c.Extra = extra
	return nil
}

// MarshalJSON writes the owed call with the keys a later build added to it.
func (o OwedCall) MarshalJSON() ([]byte, error) {
	type plain OwedCall
	return marshalCarrying(plain(o), wireKeys(reflect.TypeFor[OwedCall]()), o.Extra)
}

// UnmarshalJSON reads the owed call and keeps the keys this build does not
// know.
func (o *OwedCall) UnmarshalJSON(raw []byte) error {
	type plain OwedCall
	p := plain(*o)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[OwedCall]()))
	if err != nil {
		return err
	}
	*o = OwedCall(p)
	o.Extra = extra
	return nil
}

// MarshalJSON writes the call with the keys a later build added to it.
func (c BridgeCall) MarshalJSON() ([]byte, error) {
	type plain BridgeCall
	return marshalCarrying(plain(c), wireKeys(reflect.TypeFor[BridgeCall]()), c.Extra)
}

// UnmarshalJSON reads the call and keeps the keys this build does not know.
func (c *BridgeCall) UnmarshalJSON(raw []byte) error {
	type plain BridgeCall
	p := plain(*c)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[BridgeCall]()))
	if err != nil {
		return err
	}
	*c = BridgeCall(p)
	c.Extra = extra
	return nil
}

// MarshalJSON writes the identity with the keys a later build added to it.
func (e ElidedCall) MarshalJSON() ([]byte, error) {
	type plain ElidedCall
	return marshalCarrying(plain(e), wireKeys(reflect.TypeFor[ElidedCall]()), e.Extra)
}

// UnmarshalJSON reads the identity and keeps the keys this build does not
// know.
func (e *ElidedCall) UnmarshalJSON(raw []byte) error {
	type plain ElidedCall
	p := plain(*e)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[ElidedCall]()))
	if err != nil {
		return err
	}
	*e = ElidedCall(p)
	e.Extra = extra
	return nil
}

// MarshalJSON writes the log with the keys a later build added to it.
func (l BridgeLog) MarshalJSON() ([]byte, error) {
	type plain BridgeLog
	return marshalCarrying(plain(l), wireKeys(reflect.TypeFor[BridgeLog]()), l.Extra)
}

// UnmarshalJSON reads the log and keeps the keys this build does not know.
func (l *BridgeLog) UnmarshalJSON(raw []byte) error {
	type plain BridgeLog
	p := plain(*l)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[BridgeLog]()))
	if err != nil {
		return err
	}
	*l = BridgeLog(p)
	l.Extra = extra
	return nil
}

// MarshalJSON writes the part with the keys a later build added to it.
func (h handedSet) MarshalJSON() ([]byte, error) {
	type plain handedSet
	return marshalCarrying(plain(h), wireKeys(reflect.TypeFor[handedSet]()), h.Extra)
}

// UnmarshalJSON reads the part and keeps the keys this build does not know.
func (h *handedSet) UnmarshalJSON(raw []byte) error {
	type plain handedSet
	p := plain(*h)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[handedSet]()))
	if err != nil {
		return err
	}
	*h = handedSet(p)
	h.Extra = extra
	return nil
}

// MarshalJSON writes the set with the keys a later build added to it.
func (h HandedSecrets) MarshalJSON() ([]byte, error) {
	type plain HandedSecrets
	return marshalCarrying(plain(h), wireKeys(reflect.TypeFor[HandedSecrets]()), h.Extra)
}

// UnmarshalJSON reads the set and keeps the keys this build does not know.
func (h *HandedSecrets) UnmarshalJSON(raw []byte) error {
	type plain HandedSecrets
	p := plain(*h)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[HandedSecrets]()))
	if err != nil {
		return err
	}
	*h = HandedSecrets(p)
	h.Extra = extra
	return nil
}

// MarshalJSON writes the job's record with the keys a later build added to it.
func (l LaunchRecord) MarshalJSON() ([]byte, error) {
	type plain LaunchRecord
	return marshalCarrying(plain(l), wireKeys(reflect.TypeFor[LaunchRecord]()), l.Extra)
}

// UnmarshalJSON reads the job's record and keeps the keys this build does not
// know.
func (l *LaunchRecord) UnmarshalJSON(raw []byte) error {
	type plain LaunchRecord
	p := plain(*l)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[LaunchRecord]()))
	if err != nil {
		return err
	}
	*l = LaunchRecord(p)
	l.Extra = extra
	return nil
}

// MarshalJSON writes the measure with the keys a later build added to it.
func (m SessionMeasure) MarshalJSON() ([]byte, error) {
	type plain SessionMeasure
	return marshalCarrying(plain(m), wireKeys(reflect.TypeFor[SessionMeasure]()), m.Extra)
}

// UnmarshalJSON reads the measure and keeps the keys this build does not know.
func (m *SessionMeasure) UnmarshalJSON(raw []byte) error {
	type plain SessionMeasure
	p := plain(*m)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[SessionMeasure]()))
	if err != nil {
		return err
	}
	*m = SessionMeasure(p)
	m.Extra = extra
	return nil
}

// MarshalJSON writes the round's steps with the keys a later build added to
// them.
func (r RoundSteps) MarshalJSON() ([]byte, error) {
	type plain RoundSteps
	return marshalCarrying(plain(r), wireKeys(reflect.TypeFor[RoundSteps]()), r.Extra)
}

// UnmarshalJSON reads the round's steps and keeps the keys this build does not
// know.
func (r *RoundSteps) UnmarshalJSON(raw []byte) error {
	type plain RoundSteps
	p := plain(*r)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[RoundSteps]()))
	if err != nil {
		return err
	}
	*r = RoundSteps(p)
	r.Extra = extra
	return nil
}

// MarshalJSON writes the step with the keys a later build added to it.
func (s KeptStep) MarshalJSON() ([]byte, error) {
	return marshalCarrying(s.Step, wireKeys(reflect.TypeFor[runstep.Step]()), s.Extra)
}

// UnmarshalJSON reads the step and keeps the keys this build does not know.
func (s *KeptStep) UnmarshalJSON(raw []byte) error {
	step := s.Step
	extra, err := unmarshalCarrying(raw, &step, wireKeys(reflect.TypeFor[runstep.Step]()))
	if err != nil {
		return err
	}
	*s = KeptStep{Step: step, Extra: extra}
	return nil
}

// RunLeftOut is what a take of a run's harness memory left out, and the
// operation the take was applied under, as the run's row carries them: a take
// that waited settles its own word by it ([PendingStore.SettleMemoryTake]). NO
// EXTRA OF ITS OWN: its files are executorkeep's, compared by value, and the
// section is only ever replaced whole. So one read from the row holding more
// than this build knows, at any depth, is written back as it was read.
type RunLeftOut struct {
	take leftOutTake
	wire json.RawMessage
}

// leftOutTake is a [RunLeftOut] on the wire. OpID is empty on a row an older
// build wrote, whose word nothing settles.
type leftOutTake struct {
	OpID string `json:"op_id,omitempty"`
	executorkeep.LeftOuts
}

// NewRunLeftOut is what the take applied under opID left out, as a run's row
// carries it.
func NewRunLeftOut(opID string, left executorkeep.LeftOuts) *RunLeftOut {
	return &RunLeftOut{take: leftOutTake{OpID: opID, LeftOuts: left}}
}

// OpID is the operation of the take whose word l is, "" for none.
func (l *RunLeftOut) OpID() string {
	if l == nil {
		return ""
	}
	return l.take.OpID
}

// LeftOuts is what was left out, nil for a run whose take left nothing out.
func (l *RunLeftOut) LeftOuts() *executorkeep.LeftOuts {
	if l == nil {
		return nil
	}
	left := l.take.LeftOuts
	return &left
}

// MarshalJSON writes the section, as it was read where it holds more than this
// build knows.
func (l RunLeftOut) MarshalJSON() ([]byte, error) {
	if l.wire != nil {
		return l.wire, nil
	}
	return json.Marshal(l.take)
}

// UnmarshalJSON reads the section, keeping it as it came where this build
// would write it otherwise.
func (l *RunLeftOut) UnmarshalJSON(raw []byte) error {
	var read RunLeftOut
	if err := json.Unmarshal(raw, &read.take); err != nil {
		return err
	}
	own, err := json.Marshal(read.take)
	if err != nil {
		return err
	}
	if !bytes.Equal(own, raw) {
		read.wire = bytes.Clone(raw)
	}
	*l = read
	return nil
}
