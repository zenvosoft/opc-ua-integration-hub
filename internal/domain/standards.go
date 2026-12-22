package domain

import (
	"encoding/csv"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/platform/audit"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/fault"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/store"
)

// Codes and signal names become node IDs, JSON keys and file names.
var codePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_.-]*$`)

func code(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

func checkCode(field, c string) error {
	if !codePattern.MatchString(c) {
		return fault.Invalid(field, "%q: use letters, digits, dots, hyphens and underscores only.", c)
	}
	return nil
}

func has(text, q string) bool {
	return q == "" || strings.Contains(strings.ToLower(text), strings.ToLower(q))
}

func (s *Service) config(tx *store.Tx) Settings {
	if c, ok := s.settings.First(tx, nil); ok {
		return c
	}
	return Settings{Name: "HUB", KeepDays: 60}
}

// Config returns the settings.
func (s *Service) Config() (Settings, error) {
	var c Settings
	err := s.db.View(func(tx *store.Tx) error { c = s.config(tx); return nil })
	return c, err
}

// SaveConfig changes the settings and starts, moves or stops the hub's server.
func (s *Service) SaveConfig(actor, name string, keep, port int64) error {
	old, err := s.Config()
	if err != nil {
		return err
	}
	if err := s.Serve(port); err != nil {
		return fault.Invalid("port", "%v", err)
	}
	err = s.db.Update(func(tx *store.Tx) error {
		c := s.config(tx)
		c.Name, c.KeepDays, c.Port = name, keep, port
		var err error
		if c.ID == 0 {
			err = s.settings.Insert(tx, &c)
		} else {
			err = s.settings.Update(tx, &c)
		}
		if err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "changed", "settings", c.ID, fmt.Sprintf("name %s, keep %d days, OPC UA server port %d", name, keep, port))
	})
	if err != nil {
		_ = s.Serve(old.Port) // back to what is still stored
	}
	return err
}

// StandardRow is a standard with its size and use.
type StandardRow struct {
	Standard
	Signals  int
	Required int
	Machines int
}

// Standards lists all revisions, the newest first within each code.
func (s *Service) Standards() ([]StandardRow, error) {
	var out []StandardRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, x := range s.standards.List(tx, nil) {
			r := StandardRow{Standard: x}
			for _, g := range s.signalsOf(tx, x.ID) {
				r.Signals++
				if g.Required {
					r.Required++
				}
			}
			r.Machines = s.machines.Count(tx, func(m Machine) bool { return m.StandardID == x.ID && m.Status != Closed })
			out = append(out, r)
		}
		return nil
	})
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Code != out[b].Code {
			return out[a].Code < out[b].Code
		}
		return out[a].Revision > out[b].Revision
	})
	return out, err
}

func (s *Service) signalsOf(tx *store.Tx, standard int64) []Signal {
	list := s.signals.List(tx, func(g Signal) bool { return g.StandardID == standard })
	sort.SliceStable(list, func(a, b int) bool { return list[a].Name < list[b].Name })
	return list
}

// StandardPage is a standard with everything that belongs to it.
type StandardPage struct {
	Standard
	Signals   []Signal
	Revisions []Standard
	Machines  []Machine
	History   []audit.Entry
	Latest    bool // no newer revision exists
}

// StandardByID collects the page of a standard.
func (s *Service) StandardByID(id int64) (StandardPage, error) {
	v := StandardPage{Latest: true}
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if v.Standard, err = s.standards.Get(tx, id); err != nil {
			return err
		}
		v.Signals = s.signalsOf(tx, id)
		v.Revisions = s.standards.List(tx, func(x Standard) bool { return x.Code == v.Code })
		for _, x := range v.Revisions {
			v.Latest = v.Latest && x.Revision <= v.Revision
		}
		v.Machines = s.machines.List(tx, func(m Machine) bool { return m.StandardID == id && m.Status != Closed })
		v.History = s.audit.For(tx, "standard", id)
		return nil
	})
	return v, err
}

// SaveStandard adds a standard (id 0) or renames one.
func (s *Service) SaveStandard(actor string, id int64, newCode, name string) (int64, error) {
	newCode = code(newCode)
	err := s.db.Update(func(tx *store.Tx) error {
		if id != 0 {
			x, err := s.standards.Get(tx, id)
			if err != nil {
				return err
			}
			x.Name = name
			if err := s.standards.Update(tx, &x); err != nil {
				return err
			}
			return s.audit.Add(tx, actor, "renamed", "standard", id, x.Label()+", "+name)
		}
		if err := checkCode("code", newCode); err != nil {
			return err
		}
		if s.standards.Count(tx, func(x Standard) bool { return x.Code == newCode }) > 0 {
			return fault.Invalid("code", "Standard %s exists already. Make a new revision of it.", newCode)
		}
		x := Standard{Code: newCode, Name: name, Revision: 1, Status: Draft}
		if err := s.standards.Insert(tx, &x); err != nil {
			return err
		}
		id = x.ID
		return s.audit.Add(tx, actor, "created", "standard", id, x.Label())
	})
	return id, err
}

// Release makes a draft valid and replaces the revision before it. Machines on
// the old revision keep working until they are moved.
func (s *Service) Release(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.standards.Get(tx, id)
		if err != nil {
			return err
		}
		if x.Status != Draft {
			return fault.Invalid("", "%s is not a draft.", x.Label())
		}
		required := 0
		for _, g := range s.signalsOf(tx, id) {
			if g.Required {
				required++
			}
		}
		if required == 0 {
			return fault.Invalid("", "Mark at least one signal as required. Otherwise a machine without any data would meet the standard.")
		}
		for _, o := range s.standards.List(tx, func(o Standard) bool { return o.Code == x.Code && o.Status == Released }) {
			o.Status = Retired
			if err := s.standards.Update(tx, &o); err != nil {
				return err
			}
			if err := s.audit.Add(tx, actor, "replaced", "standard", o.ID, "by "+x.Label()); err != nil {
				return err
			}
		}
		x.Status, x.ReleasedBy, x.ReleasedAt = Released, actor, time.Now().UTC()
		if err := s.standards.Update(tx, &x); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "released", "standard", id, x.Label())
	})
}

// Revise copies a released standard into a new draft.
func (s *Service) Revise(actor string, id int64) (int64, error) {
	var next int64
	err := s.db.Update(func(tx *store.Tx) error {
		x, err := s.standards.Get(tx, id)
		if err != nil {
			return err
		}
		n := Standard{Code: x.Code, Name: x.Name, Status: Draft}
		for _, o := range s.standards.List(tx, func(o Standard) bool { return o.Code == x.Code }) {
			if o.Status == Draft {
				return fault.Invalid("", "%s is still a draft. Release or delete it first.", o.Label())
			}
			if o.Revision > x.Revision {
				return fault.Invalid("", "%s is newer. Make the new revision from that one.", o.Label())
			}
		}
		n.Revision = x.Revision + 1
		if err := s.standards.Insert(tx, &n); err != nil {
			return err
		}
		for _, g := range s.signalsOf(tx, id) {
			g.StandardID = n.ID
			if err := s.signals.Insert(tx, &g); err != nil {
				return err
			}
		}
		next = n.ID
		return s.audit.Add(tx, actor, "created", "standard", n.ID, n.Label()+" from "+x.Label())
	})
	return next, err
}

// RetireStandard ends the use of a standard for new machines.
func (s *Service) RetireStandard(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.standards.Get(tx, id)
		if err != nil {
			return err
		}
		if x.Status != Released {
			return fault.Invalid("", "Only a released standard can be retired.")
		}
		if m, used := s.machines.First(tx, func(m Machine) bool { return m.StandardID == id && m.Status != Closed }); used {
			return fault.Invalid("", "Machine %s still uses %s.", m.Code, x.Label())
		}
		x.Status = Retired
		if err := s.standards.Update(tx, &x); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "retired", "standard", id, x.Label())
	})
}

// DeleteDraft removes a draft. No machine can use a draft.
func (s *Service) DeleteDraft(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.draft(tx, id)
		if err != nil {
			return err
		}
		for _, g := range s.signalsOf(tx, id) {
			if err := s.signals.Delete(tx, g.ID); err != nil {
				return err
			}
		}
		if err := s.standards.Delete(tx, id); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "deleted draft", "standard", id, x.Label())
	})
}

func (s *Service) draft(tx *store.Tx, id int64) (Standard, error) {
	x, err := s.standards.Get(tx, id)
	if err == nil && x.Status != Draft {
		err = fault.Invalid("", "%s is %s and cannot change. Make a new revision.", x.Label(), x.Status)
	}
	return x, err
}

// SignalByID returns one signal and its standard.
func (s *Service) SignalByID(id int64) (Signal, Standard, error) {
	var g Signal
	var x Standard
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if g, err = s.signals.Get(tx, id); err != nil {
			return err
		}
		x, err = s.standards.Get(tx, g.StandardID)
		return err
	})
	return g, x, err
}

// Words splits a list of states written with commas or lines.
func Words(text string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '|' }) {
		if w = code(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

func checkSignal(g *Signal) error {
	g.Name = code(g.Name)
	if err := checkCode("name", g.Name); err != nil {
		return err
	}
	if !slices.Contains([]string{Number, Whole, Bool, Text, State}, g.Kind) {
		return fault.Invalid("kind", "%s: the kind must be number, whole, bool, text or state.", g.Name)
	}
	if !g.Numeric() {
		g.Unit, g.Low, g.High, g.Deadband = "", 0, 0, 0
	}
	if g.High < g.Low {
		return fault.Invalid("high", "%s: the plausible range ends below its start.", g.Name)
	}
	if g.Deadband < 0 {
		return fault.Invalid("deadband", "%s: the deadband cannot be negative.", g.Name)
	}
	if g.Kind != State {
		g.States = nil
		return nil
	}
	seen := map[string]bool{}
	for _, w := range g.States {
		if err := checkCode("states", w); err != nil {
			return err
		}
		if seen[w] {
			return fault.Invalid("states", "%s: state %s is listed twice.", g.Name, w)
		}
		seen[w] = true
	}
	if len(g.States) < 2 {
		return fault.Invalid("states", "%s: list at least two states.", g.Name)
	}
	return nil
}

func (s *Service) putSignal(tx *store.Tx, actor string, id int64, x Standard, g Signal) (int64, error) {
	if err := checkSignal(&g); err != nil {
		return 0, err
	}
	g.StandardID = x.ID
	if _, dup := s.signals.First(tx, func(o Signal) bool { return o.StandardID == x.ID && o.Name == g.Name && o.ID != id }); dup {
		return 0, fault.Invalid("name", "Signal %s exists already.", g.Name)
	}
	// Receivers know a signal by its name. It must mean the same in every revision.
	for _, older := range s.standards.List(tx, func(o Standard) bool { return o.Code == x.Code && o.Status != Draft }) {
		if o, ok := s.signals.First(tx, func(o Signal) bool { return o.StandardID == older.ID && o.Name == g.Name }); ok && !o.same(g) {
			return 0, fault.Invalid("name", "%s is \"%s\" in %s. Use a new name for another kind or unit, so that receivers cannot mix them up.", g.Name, o.Format(), older.Label())
		}
	}
	detail := g.Name + ", " + g.Format()
	if g.Required {
		detail += ", required"
	}
	if id == 0 {
		if err := s.signals.Insert(tx, &g); err != nil {
			return 0, err
		}
		return g.ID, s.audit.Add(tx, actor, "added signal", "standard", x.ID, detail)
	}
	old, err := s.signals.Get(tx, id)
	if err != nil {
		return 0, err
	}
	g.Meta = old.Meta
	if err := s.signals.Update(tx, &g); err != nil {
		return 0, err
	}
	return id, s.audit.Add(tx, actor, "changed signal", "standard", x.ID, detail)
}

// SaveSignal adds a signal (id 0) to a draft or changes one.
func (s *Service) SaveSignal(actor string, id, standard int64, g Signal) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.draft(tx, standard)
		if err != nil {
			return err
		}
		_, err = s.putSignal(tx, actor, id, x, g)
		return err
	})
}

// DeleteSignal removes a signal from a draft.
func (s *Service) DeleteSignal(actor string, id int64) (int64, error) {
	var standard int64
	err := s.db.Update(func(tx *store.Tx) error {
		g, err := s.signals.Get(tx, id)
		if err != nil {
			return err
		}
		if _, err := s.draft(tx, g.StandardID); err != nil {
			return err
		}
		standard = g.StandardID
		if err := s.signals.Delete(tx, id); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "removed signal", "standard", g.StandardID, g.Name)
	})
	return standard, err
}

// ImportSignals adds or changes many signals of a draft. Each line holds name,
// kind, unit, required, states, low, high, deadband and description, separated
// by commas or tabs. A wrong line stops the whole import.
func (s *Service) ImportSignals(actor string, standard int64, text string) (int, error) {
	r := csv.NewReader(strings.NewReader(text))
	if strings.Contains(text, "\t") {
		r.Comma = '\t'
	}
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, r.Comma == ','
	rows, err := r.ReadAll()
	if err != nil {
		return 0, fault.Invalid("list", "The list could not be read: %v", err)
	}
	n := 0
	err = s.db.Update(func(tx *store.Tx) error {
		x, err := s.draft(tx, standard)
		if err != nil {
			return err
		}
		for i, row := range rows {
			for len(row) < 9 {
				row = append(row, "")
			}
			for k := range row {
				row[k] = strings.TrimSpace(row[k])
			}
			if i == 0 && strings.EqualFold(row[0], "name") || strings.Join(row, "") == "" {
				continue // heading or empty line
			}
			wrong := func(what string) error { return fault.Invalid("list", "Line %d: %s", i+1, what) }
			g := Signal{Name: code(row[0]), Kind: strings.ToLower(row[1]), Unit: row[2], States: Words(row[4]), Description: row[8]}
			switch strings.ToLower(row[3]) {
			case "yes", "y", "true", "1", "required":
				g.Required = true
			case "", "no", "n", "false", "0", "optional":
			default:
				return wrong("required must be yes or no.")
			}
			for _, v := range []struct {
				text string
				to   *float64
			}{{row[5], &g.Low}, {row[6], &g.High}, {row[7], &g.Deadband}} {
				if v.text != "" {
					if *v.to, err = strconv.ParseFloat(v.text, 64); err != nil || *v.to != *v.to || *v.to > 1e15 || *v.to < -1e15 {
						return wrong("low, high and deadband must be numbers with a decimal point.")
					}
				}
			}
			id := int64(0)
			if old, ok := s.signals.First(tx, func(o Signal) bool { return o.StandardID == standard && o.Name == g.Name }); ok {
				id = old.ID
			}
			if _, err := s.putSignal(tx, actor, id, x, g); err != nil {
				if e, ok := fault.As(err); ok {
					return wrong(e.Message)
				}
				return err
			}
			n++
		}
		if n == 0 {
			return fault.Invalid("list", "There is no signal in the list.")
		}
		return nil
	})
	return n, err
}
