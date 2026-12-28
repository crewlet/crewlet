package connection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/words"
)

// past is what an agent signed in with before: its secrets, by name.
type past = map[string]string

// maxPast is how many of an agent's may wait for the vendor to end them. A vendor that
// ends none is a person's to see to long before.
const maxPast = 8

// endedBy is each secret of an agent's that the module's `revoke` ends, none where it
// has no such request.
func (v vendor) endedBy() []*module.Setting {
	party := v.forAgents()
	if v.Module.Agent == nil || v.Module.Agent.Revoke == nil {
		return nil
	}
	needs := v.needs(&module.Check{Request: *v.Module.Agent.Revoke})
	var out []*module.Setting
	for i := range party.Settings {
		if s := &party.Settings[i]; s.Kind == module.SettingSecret && needs["agent."+s.Name] {
			out = append(out, s)
		}
	}
	return out
}

// SetAside is what to seal, and under which name, before pasted takes the place of what
// agent signs in with: the vendor takes that until it is told not to, and nobody could
// tell it once the value is gone. The name is "" where there is nothing to end.
func (c *Connection) SetAside(agent string, pasted map[string]string, read Lookup) (name, value string, err error) {
	of := vendor{c}
	replaced := false
	for _, s := range of.endedBy() {
		had, there := c.stored(read, agent, "agent."+s.Name)
		replaced = replaced || there && pasted[s.Name] != "" && pasted[s.Name] != had
	}
	if !replaced {
		return "", "", nil
	}
	all, err := of.withNow(agent, read)
	if err != nil {
		return "", "", err
	}
	if len(all) > maxPast {
		return "", "", fmt.Errorf("%s has not ended %d credentials this agent had before: delete them there, "+
			"turn the agent off and on again, then paste the new one", c.Module.Title, len(all)-1)
	}
	value, err = asSealed(all)
	return c.SecretName(module.RetiredField, agent), value, err
}

// withNow is what agent signed in with before, and what it signs in with now.
func (v vendor) withNow(agent string, read Lookup) ([]past, error) {
	all, err := v.past(agent, read)
	if err != nil {
		return nil, err
	}
	if now := v.current(agent, read); len(now) > 0 && !slices.ContainsFunc(all, func(p past) bool { return maps.Equal(p, now) }) {
		all = append(all, now)
	}
	return all, nil
}

// current is what agent signs in with that `revoke` would end.
func (v vendor) current(agent string, read Lookup) past {
	out := past{}
	for _, s := range v.endedBy() {
		if has, there := v.stored(read, agent, "agent."+s.Name); there {
			out[s.Name], _ = has.(string)
		}
	}
	return out
}

// past is what is sealed of what agent signed in with before.
func (v vendor) past(agent string, read Lookup) ([]past, error) {
	if len(v.endedBy()) == 0 {
		return nil, nil
	}
	name := v.SecretName(module.RetiredField, agent)
	sealed, _ := read(name)
	return fromSealed(name, sealed)
}

func fromSealed(name, sealed string) ([]past, error) {
	if sealed == "" {
		return nil, nil
	}
	var all []past
	if err := json.Unmarshal([]byte(sealed), &all); err != nil {
		// WITHOUT THE ERROR'S OWN WORDS, which may quote what is sealed.
		return nil, fmt.Errorf("%s holds something else than Crewlet sealed there: delete it", name)
	}
	return all, nil
}

func asSealed(all []past) (string, error) {
	raw, err := json.Marshal(all)
	return string(raw), err
}

// toEnd is what of agent's past the vendor may still take and has to be told of. What it
// signs in with now is not: a save that set it aside and then failed left it there.
func (s *session) toEnd(agent string) ([]past, error) {
	all, err := s.past(agent, s.read)
	if err != nil || !s.On(agent) {
		return all, err
	}
	now := s.current(agent, s.read)
	return slices.DeleteFunc(all, func(p past) bool { return maps.Equal(p, now) }), nil
}

// leftOver is what the vendor may still take of an agent's, as a person reads it.
func (v vendor) leftOver(all []past) []seataccess.Retired {
	var out []seataccess.Retired
	for i := range all {
		label := words.And(labels(v.endedBy())) + " it had before"
		if len(all) > 1 {
			label += fmt.Sprintf(" (%d)", i+1)
		}
		out = append(out, seataccess.Retired{Label: label})
	}
	return out
}

// forget takes away what an agent signs in with, and sets aside what the step after is to end.
func (s *session) forget(_ context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	if !s.Module.Revokes() {
		// GONE, and not only off: nothing is left of it that could be turned
		// on again, so turning the agent on asks for it anew.
		return seataccess.StepResult{Gone: true, Did: "Forgot what it signed in to " + s.Module.Title + " with"}, nil
	}
	all, err := s.withNow(in.Seat.Handle, s.read)
	if err != nil {
		return seataccess.StepResult{}, err
	}
	out := seataccess.StepResult{Revoked: s.sealedFields()}
	if len(all) > 0 {
		value, err := asSealed(all)
		if err != nil {
			return seataccess.StepResult{}, err
		}
		out.Minted = []seataccess.Minted{{Field: module.RetiredField, Value: value}}
	}
	return out, nil
}

// end tells the vendor to take nothing any more of what an agent signed in with before.
//
// WHAT THE VENDOR DOES NOT KNOW IS ENDED, and so is what it refuses where nothing else
// signs the request: a token somebody deleted there already. An agent whose value
// somebody else signs in with leaves it to them.
func (s *session) end(ctx context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	handle := in.Seat.Handle
	done := seataccess.StepResult{Gone: turnsOff(in.Step.Op)}
	all, err := s.toEnd(handle)
	for _, before := range in.Prior {
		for _, m := range before.Minted {
			if m.Field == module.RetiredField {
				all, err = fromSealed(m.Field, m.Value)
			}
		}
	}
	if err != nil {
		return seataccess.StepResult{}, err
	}
	var left []past
	var why error
	for _, p := range all {
		if s.signsInAs(handle, func(field string) string { return p[field] }, s.read) != "" {
			continue
		}
		if err := s.ends(ctx, handle, p); err != nil {
			left = append(left, p)
			if why == nil {
				why = err
			}
		}
	}
	no, _ := errors.AsType[*call.Error](why)
	said := ""
	if no != nil {
		said = no.Says
	}
	if len(left) > 0 && len(left) < len(all) && s.seal != nil {
		// WHAT IS ENDED IS NOT ASKED FOR AGAIN, whatever becomes of the rest.
		value, err := asSealed(left)
		if err == nil {
			err = s.seal.Record(ctx, s.SecretName(module.RetiredField, handle), value)
		}
		if err != nil {
			return seataccess.StepResult{}, err
		}
	}
	switch {
	case why == nil:
		done.Revoked = []string{module.RetiredField}
		return done, nil
	case in.Disconnect:
		done.Revoked = []string{module.RetiredField}
		done.Did = quoting(s.Module.Title+" did not end what it signed in with, so delete that there", said)
		done.Leftover = &seataccess.Leftover{Title: credentialLeft,
			Said: quoting(s.Module.Title+" did not end what it signed in with", said), Remedy: "Delete it at " + s.Module.Title}
		return done, nil
	case no == nil || no.Outcome == module.Down || no.Outcome == module.Busy:
		return seataccess.StepResult{}, fmt.Errorf("ending what it signed in with at %s: %w", s.Module.Title, why)
	default:
		return seataccess.StepResult{Waiting: &seataccess.Waiting{Detail: quoting("Delete what it signed in with before at "+
			s.Module.Title+", which did not end it when asked", said) + "."}}, nil
	}
}

// ends asks for the end of one, as the one that it ends.
func (s *session) ends(ctx context.Context, agent string, p past) error {
	revoke, values := s.Module.Agent.Revoke, map[string]string{}
	for name, value := range p {
		values["agent."+name] = value
	}
	_, err := s.sender.Send(ctx, revoke, call.For{Agent: agent}.Signing(values))
	no, ok := errors.AsType[*call.Error](err)
	if ok && (no.Outcome == module.Gone || no.Outcome == module.Refused && !s.companySigns(revoke)) {
		return nil
	}
	return err
}

// companySigns reports whether r goes out with a secret of the company's too, whose
// refusal would say nothing of the agent's.
func (v vendor) companySigns(r *module.Request) bool {
	for place := range v.needs(&module.Check{Request: *r}) {
		if s, _ := v.Module.Find(place); s != nil && s.Kind == module.SettingSecret && strings.HasPrefix(place, "company.") {
			return true
		}
	}
	return false
}
