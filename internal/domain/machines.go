package domain

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/opcua"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/fault"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/store"
)

// MachineByID returns one machine.
func (s *Service) MachineByID(id int64) (Machine, error) {
	var m Machine
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		m, err = s.machines.Get(tx, id)
		return err
	})
	return m, err
}

// SaveMachine adds a machine (id 0) or changes one. The standard of an existing
// machine is changed with MoveTo.
func (s *Service) SaveMachine(actor string, id int64, in Machine) (int64, error) {
	in.Code = code(in.Code)
	if err := checkCode("code", in.Code); err != nil {
		return 0, err
	}
	if in.Kind == ByOPC {
		if _, err := opcua.HostPort(in.Endpoint); err != nil {
			return 0, fault.Invalid("endpoint", "%v, for example opc.tcp://192.168.10.21:4840.", err)
		}
		if in.PollSec == 0 || in.TimeoutMS == 0 {
			return 0, fault.Invalid("poll_sec", "Enter the seconds between readings and the timeout.")
		}
		in.Silence = 0
	} else {
		in.Endpoint, in.PollSec, in.TimeoutMS = "", 0, 0
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.machines.First(tx, func(m Machine) bool { return m.Code == in.Code && m.ID != id }); dup {
			return fault.Invalid("code", "Code %s is already used.", in.Code)
		}
		if id == 0 {
			x, err := s.standards.Get(tx, in.StandardID)
			if err != nil || x.Status != Released {
				return fault.Invalid("standard_id", "Choose a released standard.")
			}
			in.Status = Setup
			if err := s.machines.Insert(tx, &in); err != nil {
				return err
			}
			id = in.ID
			return s.audit.Add(tx, actor, "created", "machine", id, in.Label()+", "+x.Label()+", "+in.Connection())
		}
		old, err := s.machines.Get(tx, id)
		if err != nil {
			return err
		}
		if old.Status == Closed {
			return fault.Invalid("", "%s is retired.", old.Code)
		}
		moved := old.Endpoint != in.Endpoint
		if old.Status == Live && (moved || old.Code != in.Code || old.Kind != in.Kind) {
			return fault.Invalid("", "%s is live. Take it out of service before you change its code or connection.", old.Code)
		}
		if old.Kind != in.Kind && s.mappings.Count(tx, func(p Mapping) bool { return p.MachineID == id }) > 0 {
			return fault.Invalid("kind", "The mappings are made for the old connection. Remove them first.")
		}
		in.Meta, in.StandardID, in.Status, in.LiveBy, in.LiveAt, in.Reason = old.Meta, old.StandardID, old.Status, old.LiveBy, old.LiveAt, old.Reason
		if err := s.machines.Update(tx, &in); err != nil {
			return err
		}
		if moved { // another machine may answer there
			if err := s.uncheck(tx, id); err != nil {
				return err
			}
		}
		return s.audit.Add(tx, actor, "updated", "machine", id, in.Label()+", "+in.Connection())
	})
	if err == nil {
		s.hurry(id)
	}
	return id, err
}

func (s *Service) uncheck(tx *store.Tx, machine int64) error {
	for _, p := range s.mappings.List(tx, func(p Mapping) bool { return p.MachineID == machine && p.Checked }) {
		p.Checked = false
		if err := s.mappings.Update(tx, &p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) inSetup(tx *store.Tx, id int64) (Machine, error) {
	m, err := s.machines.Get(tx, id)
	if err == nil && m.Status != Setup {
		err = fault.Invalid("", "%s is %s. Mappings can only change while the machine is being set up.", m.Code, m.Status)
	}
	return m, err
}

// Open lists what is missing before a machine can go live.
func (s *Service) open(tx *store.Tx, m Machine) []string {
	out := []string{}
	mapped := map[int64]Mapping{}
	for _, p := range s.mappings.List(tx, func(p Mapping) bool { return p.MachineID == m.ID }) {
		mapped[p.SignalID] = p
	}
	for _, g := range s.signalsOf(tx, m.StandardID) {
		p, ok := mapped[g.ID]
		switch {
		case !ok && g.Required:
			out = append(out, g.Name+" is required and not mapped")
		case ok && !p.Checked:
			out = append(out, g.Name+" has not been compared with the machine")
		}
	}
	return out
}

// GoLive offers a machine to other systems, if everything is mapped and checked.
func (s *Service) GoLive(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, id)
		if err != nil {
			return err
		}
		if m.Status != Setup {
			return fault.Invalid("", "%s is %s.", m.Code, m.Status)
		}
		if missing := s.open(tx, m); len(missing) > 0 {
			return fault.Invalid("", "%s cannot go live yet: %s.", m.Code, strings.Join(missing, "; "))
		}
		m.Status, m.LiveBy, m.LiveAt, m.Reason = Live, actor, time.Now().UTC(), ""
		if err := s.machines.Update(tx, &m); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "set live", "machine", id, m.Code)
	})
}

// TakeOut stops offering a machine, so that it can be changed.
func (s *Service) TakeOut(actor string, id int64, reason string) error {
	return s.move(actor, id, Live, Setup, "took out of service", reason)
}

// Retire ends the use of a machine. Its history stays.
func (s *Service) Retire(actor string, id int64, reason string) error {
	return s.move(actor, id, Setup, Closed, "retired", reason)
}

// Return brings a retired machine back. Everything must be compared again.
func (s *Service) Return(actor string, id int64) error {
	return s.move(actor, id, Closed, Setup, "brought back", "")
}

func (s *Service) move(actor string, id int64, from, to, action, reason string) error {
	err := s.db.Update(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, id)
		if err != nil {
			return err
		}
		if m.Status != from {
			return fault.Invalid("", "%s is %s, not %s.", m.Code, m.Status, from)
		}
		if reason == "" && from != Closed {
			return fault.Invalid("reason", "Enter the reason.")
		}
		m.Status, m.Reason = to, reason
		if err := s.machines.Update(tx, &m); err != nil {
			return err
		}
		if to == Closed {
			if err := s.lose(tx, m.ID, time.Now(), "the machine is retired", nil); err != nil {
				return err
			}
		}
		if from == Closed {
			if err := s.uncheck(tx, id); err != nil {
				return err
			}
		}
		return s.audit.Add(tx, actor, action, "machine", id, reason)
	})
	if err == nil {
		s.hurry(id)
	}
	return err
}

// MoveTo gives a machine another standard or revision. Mappings of signals with
// the same name, kind and unit are kept, and so are their checks if the list of
// states is the same.
func (s *Service) MoveTo(actor string, id, standard int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		m, err := s.inSetup(tx, id)
		if err != nil {
			return err
		}
		to, err := s.standards.Get(tx, standard)
		if err != nil || to.Status != Released {
			return fault.Invalid("standard_id", "Choose a released standard.")
		}
		if standard == m.StandardID {
			return fault.Invalid("standard_id", "%s uses %s already.", m.Code, to.Label())
		}
		from, err := s.standards.Get(tx, m.StandardID)
		if err != nil {
			return err
		}
		next := map[string]Signal{}
		for _, g := range s.signalsOf(tx, standard) {
			next[g.Name] = g
		}
		var lost []string
		for _, g := range s.signalsOf(tx, m.StandardID) {
			n, stays := next[g.Name]
			if stays && !n.same(g) && s.readings.Count(tx, func(r Reading) bool { return r.MachineID == id && r.Signal == g.Name }) > 0 {
				return fault.Invalid("standard_id", "%s has a history of %s as %s, but %s defines it as %s.", m.Code, g.Name, g.Format(), to.Label(), n.Format())
			}
			p, mapped := s.mappings.First(tx, func(p Mapping) bool { return p.MachineID == id && p.SignalID == g.ID })
			if !mapped {
				continue
			}
			if !stays || !n.same(g) {
				lost = append(lost, g.Name)
				if err := s.unmap(tx, p, g.Name); err != nil {
					return err
				}
				continue
			}
			p.SignalID = n.ID
			p.Checked = p.Checked && slices.Equal(n.States, g.States)
			if n.Kind == State && p.Words != "" && checkMapping(m, n, &p) != nil {
				lost = append(lost, g.Name)
				if err := s.unmap(tx, p, g.Name); err != nil {
					return err
				}
				continue
			}
			if err := s.mappings.Update(tx, &p); err != nil {
				return err
			}
		}
		m.StandardID = standard
		if err := s.machines.Update(tx, &m); err != nil {
			return err
		}
		detail := from.Label() + " to " + to.Label()
		if len(lost) > 0 {
			detail += "; mappings removed: " + strings.Join(lost, ", ")
		}
		return s.audit.Add(tx, actor, "changed standard", "machine", id, detail)
	})
}

// unmap deletes a mapping. The history of the signal stays and ends with a gap.
func (s *Service) unmap(tx *store.Tx, p Mapping, signal string) error {
	if err := s.lose(tx, p.MachineID, time.Now(), "the mapping was removed", []string{signal}); err != nil {
		return err
	}
	if c, ok := s.currents.First(tx, func(c Current) bool { return c.MachineID == p.MachineID && c.Signal == signal }); ok {
		if err := s.currents.Delete(tx, c.ID); err != nil {
			return err
		}
	}
	return s.mappings.Delete(tx, p.ID)
}

// MappingByID returns a mapping with its machine and signal.
func (s *Service) MappingByID(id int64) (MappingRow, Machine, error) {
	var v MappingRow
	var m Machine
	err := s.db.View(func(tx *store.Tx) error {
		p, err := s.mappings.Get(tx, id)
		if err != nil {
			return err
		}
		if m, err = s.machines.Get(tx, p.MachineID); err != nil {
			return err
		}
		g, err := s.signals.Get(tx, p.SignalID)
		if err != nil {
			return err
		}
		v = MappingRow{Signal: g, Map: p}
		v.Now, _ = s.currents.First(tx, func(c Current) bool { return c.MachineID == m.ID && c.Signal == g.Name })
		return nil
	})
	return v, m, err
}

// checkMapping fills in defaults and finds contradictions.
func checkMapping(m Machine, g Signal, p *Mapping) error {
	p.Source = strings.TrimSpace(p.Source)
	if p.Source == "" {
		return fault.Invalid("source", "%s: enter where the machine keeps the value.", g.Name)
	}
	if m.Kind == ByOPC {
		id, err := opcua.ParseNodeID(p.Source)
		if err != nil {
			return fault.Invalid("source", "%s: %v.", g.Name, err)
		}
		p.Source = id.String()
	}
	if !g.Numeric() {
		p.Unit, p.Factor, p.Offset = "", 1, 0
	}
	if p.Factor == 0 {
		return fault.Invalid("factor", "%s: with the factor 0 the value would always be the same.", g.Name)
	}
	if p.Unit != "" && !convertible(p.Unit, g.Unit) {
		return fault.Invalid("unit", "%s: %s cannot be converted to %s.", g.Name, p.Unit, orNone(g.Unit))
	}
	words, err := parseWords(p.Words)
	if err != nil {
		return fault.Invalid("words", "%s: %v.", g.Name, err)
	}
	for k, w := range words {
		ok := true
		switch g.Kind {
		case State:
			ok = slices.ContainsFunc(g.States, func(x string) bool { return strings.EqualFold(x, w) })
		case Bool:
			ok = strings.EqualFold(w, "true") || strings.EqualFold(w, "false")
		case Number, Whole:
			ok = textRaw(w).number
		}
		if !ok {
			return fault.Invalid("words", "%s: %q is translated to %q, which is not a valid %s.", g.Name, k, w, g.Kind)
		}
	}
	return nil
}

func orNone(unit string) string {
	if unit == "" {
		return "a value without unit"
	}
	return unit
}

// SaveMapping adds a mapping (id 0) or changes one. It must be compared with
// the machine again afterwards.
func (s *Service) SaveMapping(actor string, id, machine int64, in Mapping) error {
	err := s.db.Update(func(tx *store.Tx) error {
		m, err := s.inSetup(tx, machine)
		if err != nil {
			return err
		}
		g, err := s.signals.Get(tx, in.SignalID)
		if err != nil || g.StandardID != m.StandardID {
			return fault.Invalid("signal_id", "Choose a signal of the machine's standard.")
		}
		if err := checkMapping(m, g, &in); err != nil {
			return err
		}
		if _, dup := s.mappings.First(tx, func(p Mapping) bool {
			return p.MachineID == machine && p.SignalID == in.SignalID && p.ID != id
		}); dup {
			return fault.Invalid("signal_id", "%s is mapped already.", g.Name)
		}
		in.MachineID = machine
		in.Checked, in.CheckedBy, in.CheckedAt = false, "", time.Time{}
		if id == 0 {
			err = s.mappings.Insert(tx, &in)
		} else {
			var old Mapping
			if old, err = s.mappings.Get(tx, id); err != nil {
				return err
			}
			if old.SignalID != in.SignalID {
				return fault.Invalid("signal_id", "Remove this mapping and add a new one for another signal.")
			}
			in.Meta = old.Meta
			err = s.mappings.Update(tx, &in)
		}
		if err != nil {
			return err
		}
		// The last value was made with the old rule.
		if err := s.lose(tx, machine, time.Now(), "the mapping has changed", []string{g.Name}); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "mapped", "machine", machine, fmt.Sprintf("%s from %s, %s", g.Name, in.Source, in.Rule(g)))
	})
	if err == nil {
		s.hurry(machine)
	}
	return err
}

// DeleteMapping removes a mapping.
func (s *Service) DeleteMapping(actor string, id int64) (int64, error) {
	var machine int64
	err := s.db.Update(func(tx *store.Tx) error {
		p, err := s.mappings.Get(tx, id)
		if err != nil {
			return err
		}
		if _, err := s.inSetup(tx, p.MachineID); err != nil {
			return err
		}
		g, err := s.signals.Get(tx, p.SignalID)
		if err != nil {
			return err
		}
		machine = p.MachineID
		if err := s.unmap(tx, p, g.Name); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "removed mapping", "machine", machine, g.Name)
	})
	return machine, err
}

// CopyMappings takes over the mappings of a machine with the same standard,
// for example of an equal model. Each one must still be compared.
func (s *Service) CopyMappings(actor string, id, from int64) (int, error) {
	n := 0
	err := s.db.Update(func(tx *store.Tx) error {
		m, err := s.inSetup(tx, id)
		if err != nil {
			return err
		}
		o, err := s.machines.Get(tx, from)
		if err != nil || from == id {
			return fault.Invalid("from", "Choose another machine.")
		}
		if o.StandardID != m.StandardID || o.Kind != m.Kind {
			return fault.Invalid("from", "%s has another standard or another kind of connection.", o.Code)
		}
		for _, p := range s.mappings.List(tx, func(p Mapping) bool { return p.MachineID == from }) {
			if s.mappings.Count(tx, func(x Mapping) bool { return x.MachineID == id && x.SignalID == p.SignalID }) > 0 {
				continue // what is there already stays
			}
			p.MachineID, p.Checked, p.CheckedBy, p.CheckedAt = id, false, "", time.Time{}
			if err := s.mappings.Insert(tx, &p); err != nil {
				return err
			}
			n++
		}
		if n == 0 {
			return fault.Invalid("from", "%s has no mapping that is missing here.", o.Code)
		}
		return s.audit.Add(tx, actor, "copied mappings", "machine", id, fmt.Sprintf("%d from %s", n, o.Code))
	})
	if err == nil {
		s.hurry(id)
	}
	return n, err
}

// Compare records what the machine's own display shows next to the converted
// value. A difference within the tolerance passes. unit is the unit on the
// display. A value that does not match has to be mapped anew.
func (s *Service) Compare(actor string, id int64, shown, unit string, tolerance float64) (Check, error) {
	var c Check
	err := s.db.Update(func(tx *store.Tx) error {
		p, err := s.mappings.Get(tx, id)
		if err != nil {
			return err
		}
		m, err := s.machines.Get(tx, p.MachineID)
		if err != nil {
			return err
		}
		if m.Status == Closed {
			return fault.Invalid("", "%s is retired.", m.Code)
		}
		g, err := s.signals.Get(tx, p.SignalID)
		if err != nil {
			return err
		}
		now, ok := s.currents.First(tx, func(x Current) bool { return x.MachineID == m.ID && x.Signal == g.Name })
		if !ok || !now.Usable() {
			return fault.Invalid("", "%s has no usable value that could be compared.", g.Name)
		}
		shown = strings.TrimSpace(shown)
		c = Check{MachineID: m.ID, Signal: g.Name, At: time.Now().UTC(), By: actor, Shown: shown, Read: now.V.Show(g)}
		if g.Numeric() {
			if unit == "" {
				unit = g.Unit
			}
			if !convertible(unit, g.Unit) {
				return fault.Invalid("unit", "%s cannot be converted to %s.", unit, orNone(g.Unit))
			}
			v, err := strconv.ParseFloat(shown, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return fault.Invalid("shown", "Enter the number on the display, with a decimal point.")
			}
			want, _ := Convert(v, unit, g.Unit) // the units fit, see above
			edge, _ := Convert(v+tolerance, unit, g.Unit)
			allowed := math.Abs(edge - want)
			if allowed < g.Deadband {
				return fault.Invalid("tolerance", "Changes up to %s %s are not recorded. Allow at least that much.", number(g.Deadband), g.Unit)
			}
			c.Shown, c.Read, c.Tolerance = strings.TrimSpace(shown+" "+unit), strings.TrimSpace(c.Read+" "+g.Unit), tolerance
			c.OK = math.Abs(now.V.N-want) <= allowed+1e-9*math.Max(1, math.Abs(want))
		} else {
			if shown == "" {
				return fault.Invalid("shown", "Enter what the display shows, in the words of the standard.")
			}
			c.OK = strings.EqualFold(shown, c.Read)
		}
		if err := s.checks.Insert(tx, &c); err != nil {
			return err
		}
		p.Checked, p.CheckedBy, p.CheckedAt = c.OK, actor, c.At
		if err := s.mappings.Update(tx, &p); err != nil {
			return err
		}
		word := "compared, right"
		if !c.OK {
			word = "compared, wrong"
		}
		return s.audit.Add(tx, actor, word, "machine", m.ID, fmt.Sprintf("%s: display %s, hub %s", g.Name, c.Shown, c.Read))
	})
	return c, err
}
