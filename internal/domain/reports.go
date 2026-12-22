package domain

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/opcua"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/audit"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/store"
)

// MappingRow is a signal of a machine with its mapping and value. Map.ID is 0
// when the signal is not mapped.
type MappingRow struct {
	Signal Signal
	Map    Mapping
	Now    Current
}

// Mapped reports whether the signal has a source.
func (r MappingRow) Mapped() bool { return r.Map.ID != 0 }

// Show prints the current value with its unit, or nothing.
func (r MappingRow) Show() string {
	if !r.Now.Usable() {
		return ""
	}
	v := r.Now.V.Show(r.Signal)
	if r.Signal.Unit != "" {
		v += " " + r.Signal.Unit
	}
	return v
}

// MachineRow is a machine with its values.
type MachineRow struct {
	Machine
	Standard Standard
	Link     Link
	Rows     []MappingRow
	Mapped   int
	Good     int // mapped signals with a usable value
	Checked  int
	Open     []string // what is missing before it can go live
	Newer    bool     // a newer revision of the standard is released
}

// StatusText puts status and data into words.
func (r MachineRow) StatusText() string {
	switch {
	case r.Status == Closed:
		return "Retired"
	case r.Status == Setup:
		return "Being set up"
	case r.Good == 0:
		return "Live, no data"
	case r.Good < r.Mapped:
		return "Live, values missing"
	case r.Checked < r.Mapped:
		return "Live, check failed"
	}
	return "Live"
}

// StatusKind is the badge colour.
func (r MachineRow) StatusKind() string {
	return map[string]string{"Retired": "muted", "Being set up": "info", "Live, no data": "bad", "Live, values missing": "warn", "Live, check failed": "warn", "Live": "good"}[r.StatusText()]
}

// ClockOff reports a machine clock that is more than a minute wrong.
func (r MachineRow) ClockOff() bool { return r.Link.Timed && r.Link.Skew.Abs() > time.Minute }

// Trouble is the last connection problem with a hint.
func (r MachineRow) Trouble() string { return plain(r.Link.Problem) }

func (s *Service) machineRow(tx *store.Tx, m Machine) (MachineRow, error) {
	r := MachineRow{Machine: m, Link: s.LinkOf(m.ID)}
	var err error
	if r.Standard, err = s.standards.Get(tx, m.StandardID); err != nil {
		return r, err
	}
	r.Newer = s.standards.Count(tx, func(x Standard) bool {
		return x.Code == r.Standard.Code && x.Revision > r.Standard.Revision && x.Status == Released
	}) > 0
	maps := map[int64]Mapping{}
	for _, p := range s.mappings.List(tx, func(p Mapping) bool { return p.MachineID == m.ID }) {
		maps[p.SignalID] = p
	}
	now := map[string]Current{}
	for _, c := range s.currents.List(tx, func(c Current) bool { return c.MachineID == m.ID }) {
		now[c.Signal] = c
	}
	for _, g := range s.signalsOf(tx, m.StandardID) {
		x := MappingRow{Signal: g, Map: maps[g.ID]}
		if x.Mapped() {
			x.Now = now[g.Name]
			r.Mapped++
			if x.Now.Usable() {
				r.Good++
			}
			if x.Map.Checked {
				r.Checked++
			}
		}
		r.Rows = append(r.Rows, x)
	}
	if m.Status == Setup {
		r.Open = s.open(tx, m)
	}
	return r, nil
}

// Board lists all machines with their values, by code.
func (s *Service) Board() ([]MachineRow, error) {
	var out []MachineRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, m := range s.machines.List(tx, nil) {
			r, err := s.machineRow(tx, m)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return nil
	})
	sort.SliceStable(out, func(a, b int) bool { return out[a].Code < out[b].Code })
	return out, err
}

// MachinePage is everything on the page of a machine.
type MachinePage struct {
	MachineRow
	Checks  []Check  // newest first
	Former  []string // signals that have a history, but no mapping now
	Similar []Machine
	History []audit.Entry
}

// MachinePage collects the page of a machine.
func (s *Service) MachinePage(id int64) (MachinePage, error) {
	var v MachinePage
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, id)
		if err != nil {
			return err
		}
		if v.MachineRow, err = s.machineRow(tx, m); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, r := range v.Rows {
			seen[r.Signal.Name] = r.Mapped()
		}
		for _, r := range s.readings.List(tx, func(r Reading) bool { return r.MachineID == id }) {
			if !seen[r.Signal] {
				seen[r.Signal] = true
				v.Former = append(v.Former, r.Signal)
			}
		}
		list := s.checks.List(tx, func(c Check) bool { return c.MachineID == id })
		for i := len(list) - 1; i >= 0 && len(v.Checks) < 30; i-- {
			v.Checks = append(v.Checks, list[i])
		}
		if m.Status == Setup {
			v.Similar = s.machines.List(tx, func(o Machine) bool {
				return o.ID != id && o.StandardID == m.StandardID && o.Kind == m.Kind && s.mappings.Count(tx, func(p Mapping) bool { return p.MachineID == o.ID }) > 0
			})
		}
		v.History = s.audit.For(tx, "machine", id)
		return nil
	})
	return v, err
}

// Span is a stretch of time with one reading, cut to the period asked for.
type Span struct {
	Reading
	From, To time.Time
}

// spans returns the readings of a signal that touch a period, oldest first.
func (s *Service) spans(tx *store.Tx, machine int64, signal string, from, to time.Time) []Span {
	list := s.readings.List(tx, func(r Reading) bool { return r.MachineID == machine && r.Signal == signal && r.At.Before(to) })
	var out []Span
	for i, r := range list {
		end := to
		if i+1 < len(list) {
			end = list[i+1].At
		}
		start := r.At
		if start.Before(from) {
			start = from
		}
		if end.After(start) {
			out = append(out, Span{r, start, end})
		}
	}
	return out
}

// Trend is the history of one signal of one machine.
type Trend struct {
	Machine       Machine
	Signal        Signal
	From, To      time.Time
	Spans         []Span
	Usable, Known time.Duration
	Low, High     float64
	Average       float64
	Any           bool
	StateTime     []StateTime
}

// Percent is the time with a usable value ÷ the time since the first reading × 100.
func (t Trend) Percent() float64 { return share(t.Usable, t.Known) }

func share(part, whole time.Duration) float64 {
	if whole <= 0 {
		return 0
	}
	return float64(part) / float64(whole) * 100
}

// StateTime is the time that a machine spent in a standard state.
type StateTime struct {
	State   string
	Time    time.Duration
	Percent float64 // of the time with a known state
}

// stateTimes adds up the time per state, in the order of the standard.
func stateTimes(g Signal, spans []Span) []StateTime {
	sum, all := map[string]time.Duration{}, time.Duration(0)
	for _, x := range spans {
		if x.Quality != Bad {
			sum[x.V.T] += x.To.Sub(x.From)
			all += x.To.Sub(x.From)
		}
	}
	names := append([]string(nil), g.States...)
	for n := range sum { // states of an older revision
		known := false
		for _, x := range names {
			known = known || x == n
		}
		if !known {
			names = append(names, n)
		}
	}
	sort.Strings(names[len(g.States):])
	var out []StateTime
	for _, n := range names {
		out = append(out, StateTime{n, sum[n], share(sum[n], all)})
	}
	return out
}

// Trend reads the history of a signal. Average = sum of (value × how long it
// was valid) ÷ time with a usable value.
func (s *Service) Trend(machine int64, signal string, from, to time.Time) (Trend, error) {
	v := Trend{From: from, To: to}
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if v.Machine, err = s.machines.Get(tx, machine); err != nil {
			return err
		}
		ok := false
		if v.Signal, ok = s.signals.First(tx, func(g Signal) bool { return g.StandardID == v.Machine.StandardID && g.Name == code(signal) }); !ok {
			// The machine may have delivered it under an earlier standard.
			old := s.readings.Count(tx, func(r Reading) bool { return r.MachineID == machine && r.Signal == code(signal) }) > 0
			if v.Signal, ok = s.signals.First(tx, func(g Signal) bool { return g.Name == code(signal) }); !ok || !old {
				return store.ErrNotFound
			}
		}
		v.Spans = s.spans(tx, machine, v.Signal.Name, from, to)
		sum := 0.0
		for _, x := range v.Spans {
			d := x.To.Sub(x.From)
			v.Known += d
			if x.Quality == Bad {
				continue
			}
			v.Usable += d
			sum += x.V.N * d.Seconds()
			if !v.Any || x.V.N < v.Low {
				v.Low = x.V.N
			}
			if !v.Any || x.V.N > v.High {
				v.High = x.V.N
			}
			v.Any = true
		}
		if v.Usable > 0 {
			v.Average = sum / v.Usable.Seconds()
		}
		if v.Signal.Kind == State {
			v.StateTime = stateTimes(v.Signal, v.Spans)
		}
		return nil
	})
	return v, err
}

// Quality tells how complete the data of a machine is.
type Quality struct {
	Machine Machine
	Signals int
	Usable  time.Duration // added up over all signals
	Known   time.Duration
	Gaps    int // times in which a signal became unusable
	Worst   string
	worst   float64
}

// Percent is usable time ÷ time since the first reading × 100, over all signals.
func (q Quality) Percent() float64 { return share(q.Usable, q.Known) }

// Usage is the time per standard state of one machine.
type Usage struct {
	Machine Machine
	Signal  string
	States  []StateTime
}

// Report compares machines over a period, whoever built them.
func (s *Service) Report(from, to time.Time) ([]Quality, []Usage, error) {
	if now := time.Now(); to.After(now) {
		to = now
	}
	var quality []Quality
	var usage []Usage
	err := s.db.View(func(tx *store.Tx) error {
		for _, m := range s.machines.List(tx, func(m Machine) bool { return m.Status != Closed }) {
			q := Quality{Machine: m, worst: 101}
			for _, g := range s.signalsOf(tx, m.StandardID) {
				if s.mappings.Count(tx, func(p Mapping) bool { return p.MachineID == m.ID && p.SignalID == g.ID }) == 0 {
					continue
				}
				list := s.spans(tx, m.ID, g.Name, from, to)
				q.Signals++
				usable, known := time.Duration(0), time.Duration(0)
				for i, x := range list {
					d := x.To.Sub(x.From)
					known += d
					if x.Quality != Bad {
						usable += d
					} else if i > 0 && list[i-1].Quality != Bad {
						q.Gaps++
					}
				}
				q.Usable, q.Known = q.Usable+usable, q.Known+known
				if p := share(usable, known); known > 0 && p < 100 && p < q.worst {
					q.Worst, q.worst = g.Name, p
				}
				if g.Kind == State && usable > 0 {
					usage = append(usage, Usage{m, g.Name, stateTimes(g, list)})
				}
			}
			quality = append(quality, q)
		}
		return nil
	})
	sort.SliceStable(quality, func(a, b int) bool { return quality[a].Machine.Code < quality[b].Machine.Code })
	sort.SliceStable(usage, func(a, b int) bool { return usage[a].Machine.Code < usage[b].Machine.Code })
	return quality, usage, err
}

// opcItem is a value in the form in which the hub offers it with OPC UA.
func (r MappingRow) opcItem() opcua.Item {
	it := opcua.Item{Name: r.Signal.Name, Description: r.Signal.Description, Unit: r.Signal.Unit, Value: opcua.DataValue{Source: r.Now.Since}}
	v := &it.Value
	switch r.Signal.Kind {
	case Bool:
		it.Type, v.Value = opcua.TypeBool, r.Now.V.N != 0
	case Whole:
		it.Type, v.Value = opcua.TypeWhole, int64(r.Now.V.N)
	case Number:
		it.Type, v.Value = opcua.TypeNumber, r.Now.V.N
	default:
		it.Type, v.Value = opcua.TypeText, r.Now.V.T
	}
	switch {
	case r.Now.ID == 0:
		v.Value, v.Status = nil, opcua.BadWaitingForData
	case r.Now.Quality == Bad:
		v.Value, v.Status = nil, opcua.BadNoData
	case r.Now.Quality == Uncertain:
		v.Status = opcua.UncertainLastUsable
	}
	return it
}

// Offered lists the live machines for the hub's own OPC UA server.
func (s *Service) Offered() []opcua.Folder {
	board, err := s.Board()
	if err != nil {
		return nil
	}
	var out []opcua.Folder
	for _, m := range board {
		if m.Status != Live {
			continue
		}
		f := opcua.Folder{Name: m.Code, Description: m.Name}
		for _, r := range m.Rows {
			if r.Mapped() {
				f.Items = append(f.Items, r.opcItem())
			}
		}
		out = append(out, f)
	}
	return out
}

// Serve starts, moves or stops the hub's own OPC UA server. Port 0 stops it.
func (s *Service) Serve(port int64) error {
	s.serving.Lock()
	defer s.serving.Unlock()
	if port == s.port {
		return nil
	}
	var next *opcua.Server
	if port != 0 {
		var err error
		if next, err = opcua.Listen(net.JoinHostPort(s.Host, strconv.FormatInt(port, 10)), s.Offered); err != nil {
			return fmt.Errorf("the OPC UA server cannot use port %d: %w", port, err)
		}
	}
	if s.server != nil {
		_ = s.server.Close()
	}
	s.server, s.port = next, port
	return nil
}

// Clients is the number of programs that read from the hub's OPC UA server.
func (s *Service) Clients() int {
	s.serving.Lock()
	defer s.serving.Unlock()
	if s.server == nil {
		return 0
	}
	return s.server.Clients()
}
