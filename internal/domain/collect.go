package domain

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/opcua"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/fault"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/store"
)

// LinkOf returns what is known about a connection since the start.
func (s *Service) LinkOf(id int64) Link {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.links[id]; l != nil {
		return *l
	}
	return Link{}
}

func (s *Service) setLink(id int64, fn func(*Link)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.links[id] == nil {
		s.links[id] = &Link{}
	}
	fn(s.links[id])
}

// hurry reads a machine again at once instead of waiting for its turn.
func (s *Service) hurry(id int64) {
	s.setLink(id, func(l *Link) { l.fails, l.next = 0, time.Time{} })
}

func (s *Service) lineOf(id int64) *line {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lines[id] == nil {
		s.lines[id] = &line{}
	}
	return s.lines[id]
}

// use runs fn with an open connection. A connection that broke since the last
// reading is opened once more. The caller holds l.mu.
func (l *line) use(m Machine, fn func(*opcua.Client) error) error {
	key := fmt.Sprint(m.Endpoint, " ", m.TimeoutMS, " ", m.PollSec)
	for {
		if l.client != nil && (l.key != key || l.client.Stale()) {
			l.client.Close()
			l.client = nil
		}
		fresh := l.client == nil
		if fresh {
			session := max(2*time.Minute, 3*time.Duration(m.PollSec)*time.Second)
			c, err := opcua.Dial(m.Endpoint, time.Duration(m.TimeoutMS)*time.Millisecond, session)
			if err != nil {
				return fmt.Errorf("no connection: %w", err)
			}
			l.client, l.key = c, key
		}
		err := fn(l.client)
		if err == nil {
			return nil
		}
		l.client.Drop()
		l.client = nil
		if fresh {
			return fmt.Errorf("no answer: %w", err)
		}
	}
}

// task is a machine with what has to be read from it.
type task struct {
	machine  Machine
	mappings []Mapping
	signals  map[int64]Signal
}

func (s *Service) task(tx *store.Tx, id int64) (task, error) {
	m, err := s.machines.Get(tx, id)
	if err != nil {
		return task{}, err
	}
	t := task{machine: m, signals: map[int64]Signal{}}
	for _, g := range s.signalsOf(tx, m.StandardID) {
		t.signals[g.ID] = g
	}
	t.mappings = s.mappings.List(tx, func(p Mapping) bool { return p.MachineID == id })
	return t, nil
}

// arrival is a converted value with the name of its signal.
type arrival struct {
	signal  Signal
	mapping Mapping
	result  Result
}

// ReadNow reads all mapped values of a machine once and returns how many of
// them can be used.
func (s *Service) ReadNow(id int64) (good, all int, err error) {
	var t task
	if err := s.db.View(func(tx *store.Tx) error {
		var err error
		t, err = s.task(tx, id)
		return err
	}); err != nil {
		return 0, 0, err
	}
	m := t.machine
	switch {
	case m.Kind != ByOPC:
		return 0, 0, fault.Invalid("", "%s sends its values to the API. The hub cannot ask for them.", m.Code)
	case m.Status == Closed:
		return 0, 0, fault.Invalid("", "%s is retired.", m.Code)
	case len(t.mappings) == 0:
		return 0, 0, fault.Invalid("", "%s has no mappings yet.", m.Code)
	}
	nodes := []opcua.NodeID{opcua.CurrentTime}
	for _, p := range t.mappings {
		n, err := opcua.ParseNodeID(p.Source)
		if err != nil {
			return 0, 0, fmt.Errorf("mapping %d: %w", p.ID, err)
		}
		nodes = append(nodes, n)
	}
	l := s.lineOf(id)
	l.mu.Lock()
	defer l.mu.Unlock()
	var values []opcua.DataValue
	err = l.use(m, func(c *opcua.Client) error {
		var err error
		values, err = c.Read(nodes)
		return err
	})
	now := time.Now()
	if err != nil {
		problem := err.Error()
		s.setLink(id, func(l *Link) { l.Problem = problem; l.fails++ })
		if e := s.db.Update(func(tx *store.Tx) error { return s.lose(tx, id, now, problem, nil) }); e != nil {
			return 0, 0, e
		}
		return 0, 0, fault.Invalid("", "%s: %s", m.Code, problem)
	}
	list := make([]arrival, 0, len(t.mappings))
	for i, p := range t.mappings {
		v := values[i+1]
		in := Input{Value: v.Value, Quality: v.Status.Severity()}
		if in.Quality != Good {
			in.Problem = "the machine reports " + v.Status.String()
		}
		g := t.signals[p.SignalID]
		r := p.Apply(g, in)
		if r.Quality != Bad {
			good++
		}
		list = append(list, arrival{g, p, r})
	}
	if _, err := s.book(id, now, list); err != nil {
		return 0, 0, err
	}
	s.setLink(id, func(l *Link) {
		l.Contact, l.Problem, l.fails = now, "", 0
		clock, ok := values[0].Value.(time.Time)
		if l.Timed = ok && !clock.IsZero(); l.Timed {
			l.Skew = clock.Sub(now)
		}
	})
	return good, len(list), nil
}

// book stores readings that differ from the last ones. A mapping that was
// changed or removed in the meantime is left out.
func (s *Service) book(id int64, at time.Time, list []arrival) (int, error) {
	changed := 0
	err := s.db.Update(func(tx *store.Tx) error {
		for _, a := range list {
			if p, err := s.mappings.Get(tx, a.mapping.ID); err != nil || p.Version != a.mapping.Version && !sameRule(p, a.mapping) {
				continue
			}
			did, err := s.record(tx, id, at, a.signal, a.result)
			if err != nil {
				return err
			}
			if did {
				changed++
			}
		}
		return nil
	})
	return changed, err
}

func sameRule(a, b Mapping) bool {
	return a.MachineID == b.MachineID && a.SignalID == b.SignalID && a.Source == b.Source && a.Element == b.Element && a.Bit == b.Bit && a.Unit == b.Unit && a.Factor == b.Factor && a.Offset == b.Offset && a.Words == b.Words
}

// record writes a reading if it differs from the current one by more than the
// deadband.
func (s *Service) record(tx *store.Tx, machine int64, at time.Time, g Signal, r Result) (bool, error) {
	at = at.UTC()
	c, known := s.currents.First(tx, func(c Current) bool { return c.MachineID == machine && c.Signal == g.Name })
	if known && c.Quality == r.Quality && c.Problem == r.Problem && c.V.T == r.V.T {
		if step := math.Abs(c.V.N - r.V.N); step == 0 || step <= g.Deadband {
			return false, nil
		}
	}
	if known && at.Before(c.Since) {
		at = c.Since // the clock was set back
	}
	if err := s.readings.Insert(tx, &Reading{MachineID: machine, Signal: g.Name, At: at, V: r.V, Quality: r.Quality, Problem: r.Problem, Raw: r.Raw}); err != nil {
		return false, err
	}
	c.MachineID, c.Signal, c.Since, c.V, c.Quality, c.Problem, c.Raw = machine, g.Name, at, r.V, r.Quality, r.Problem, r.Raw
	if known {
		return true, s.currents.Update(tx, &c)
	}
	return true, s.currents.Insert(tx, &c)
}

// lose marks values as not usable from a time on. names nil means all.
func (s *Service) lose(tx *store.Tx, machine int64, at time.Time, problem string, names []string) error {
	for _, c := range s.currents.List(tx, func(c Current) bool { return c.MachineID == machine }) {
		if names != nil && names[0] != c.Signal || names == nil && c.Quality == Bad {
			continue
		}
		if _, err := s.record(tx, machine, at, Signal{Name: c.Signal}, Result{Quality: Bad, Problem: problem}); err != nil {
			return err
		}
	}
	return nil
}

// Received is the answer to a program that has sent values.
type Received struct {
	Used    int      `json:"used"`
	Bad     int      `json:"bad"`
	Changed int      `json:"changed"`
	Ignored []string `json:"ignored"` // names without a mapping
}

// Heard is a value that a machine has sent under its own name.
type Heard struct {
	Name  string
	Value string
	At    time.Time
}

// Push takes the values of a machine that sends them, under the vendor's names.
func (s *Service) Push(machine string, at time.Time, values map[string]any) (Received, error) {
	out := Received{Ignored: []string{}}
	if len(values) == 0 {
		return out, fault.Invalid("", "Send at least one value.")
	}
	now := time.Now()
	if at.IsZero() {
		at = now
	}
	if at.After(now.Add(time.Minute)) {
		return out, fault.Invalid("", "The time %s is in the future. Check the clock of the sender.", at.Format(time.RFC3339))
	}
	var t task
	err := s.db.View(func(tx *store.Tx) error {
		m, ok := s.machines.First(tx, func(m Machine) bool { return m.Code == code(machine) })
		if !ok {
			return store.ErrNotFound
		}
		if m.Kind != ByPush {
			return fault.Invalid("", "The hub reads %s itself. It does not take values for it.", m.Code)
		}
		if m.Status == Closed {
			return fault.Invalid("", "%s is retired.", m.Code)
		}
		var err error
		if t, err = s.task(tx, m.ID); err != nil {
			return err
		}
		for _, c := range s.currents.List(tx, func(c Current) bool { return c.MachineID == m.ID }) {
			// A gap that the hub noticed itself may be filled up by late values.
			if at.Before(c.Since) && c.Quality != Bad {
				return fault.Invalid("", "There is already a newer value, from %s. Send values in the order of time.", c.Since.Format(time.RFC3339))
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	used := map[string]bool{}
	var list []arrival
	for _, p := range t.mappings {
		v, ok := values[p.Source]
		if !ok {
			continue
		}
		used[p.Source] = true
		g := t.signals[p.SignalID]
		r := p.Apply(g, Input{Value: v, Quality: Good})
		if r.Quality == Bad {
			out.Bad++
		} else {
			out.Used++
		}
		list = append(list, arrival{g, p, r})
	}
	id := t.machine.ID
	if out.Changed, err = s.book(id, at, list); err != nil {
		return out, err
	}
	s.mu.Lock()
	if s.heard[id] == nil {
		s.heard[id] = map[string]Heard{}
	}
	for k, v := range values {
		if !used[k] {
			out.Ignored = append(out.Ignored, k)
		}
		if _, old := s.heard[id][k]; old || len(s.heard[id]) < 1000 {
			s.heard[id][k] = Heard{Name: k, Value: short(opcua.Show(v)), At: at}
		}
	}
	s.mu.Unlock()
	sort.Strings(out.Ignored)
	s.setLink(id, func(l *Link) { l.Contact, l.Problem = now, "" })
	return out, nil
}

// HeardFrom lists what a pushing machine has sent since the hub was started.
func (s *Service) HeardFrom(id int64) []Heard {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Heard, 0, len(s.heard[id]))
	for _, h := range s.heard[id] {
		out = append(out, h)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// Browse lists the children of a node on the machine's server. The empty node
// is the folder Objects.
func (s *Service) Browse(id int64, node string) ([]opcua.Node, error) {
	m, err := s.MachineByID(id)
	if err != nil {
		return nil, err
	}
	if m.Kind != ByOPC {
		return nil, fault.Invalid("", "%s has no OPC UA server.", m.Code)
	}
	at := opcua.Objects
	if node != "" {
		if at, err = opcua.ParseNodeID(node); err != nil {
			return nil, fault.Invalid("node", "%v.", err)
		}
	}
	l := s.lineOf(id)
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []opcua.Node
	var refused opcua.Status
	err = l.use(m, func(c *opcua.Client) error {
		var err error
		if out, err = c.Browse(at); errors.As(err, &refused) {
			return nil // the server is there, only the node is not
		}
		for i := range out {
			out[i].ID = c.Durable(out[i].ID)
		}
		return err
	})
	if err != nil {
		return nil, fault.Invalid("", "%v", err)
	}
	if refused != opcua.Good {
		return nil, fault.Invalid("", "%v", refused)
	}
	return out, nil
}

// Connection is what a server tells about itself.
type Connection struct {
	Endpoints  []opcua.Endpoint
	Usable     bool // one endpoint fits the hub
	Problem    string
	Session    bool // a session could be opened
	Namespaces []string
	Took       time.Duration
}

// TestConnection finds out why a machine can or cannot be read.
func (s *Service) TestConnection(id int64) (Connection, error) {
	var v Connection
	m, err := s.MachineByID(id)
	if err != nil {
		return v, err
	}
	if m.Kind != ByOPC {
		return v, fault.Invalid("", "%s has no OPC UA server.", m.Code)
	}
	began, timeout := time.Now(), time.Duration(m.TimeoutMS)*time.Millisecond
	if v.Endpoints, err = opcua.Endpoints(m.Endpoint, timeout); err != nil {
		v.Problem = err.Error()
		return v, nil
	}
	for _, e := range v.Endpoints {
		v.Usable = v.Usable || e.Usable()
	}
	c, err := opcua.Dial(m.Endpoint, timeout, time.Minute)
	if err != nil {
		v.Problem = err.Error()
		return v, nil
	}
	v.Session, v.Namespaces, v.Took = true, c.NamespaceList(), time.Since(began)
	c.Close()
	return v, nil
}

// Start runs collection and housekeeping until ctx ends.
func (s *Service) Start(ctx context.Context) error {
	s.start = time.Now()
	if err := s.noteStop(); err != nil {
		return err
	}
	cfg, err := s.Config()
	if err != nil {
		return err
	}
	if err := s.Serve(cfg.Port); err != nil {
		return fmt.Errorf("%w. Free the port and start again", err)
	}
	go func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		beat, clean := time.Now(), time.Time{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			now := time.Now()
			s.schedule(now)
			s.watchSilence(now)
			if now.Sub(beat) >= time.Minute {
				beat = now
				_ = s.beat(now) // tried again in a minute
			}
			if now.Sub(clean) >= time.Hour {
				clean = now
				_ = s.prune(now)
			}
		}
	}()
	return nil
}

func (s *Service) schedule(now time.Time) {
	var due []Machine
	_ = s.db.View(func(tx *store.Tx) error {
		due = s.machines.List(tx, func(m Machine) bool {
			return m.Status != Closed && m.Kind == ByOPC && s.mappings.Count(tx, func(p Mapping) bool { return p.MachineID == m.ID }) > 0
		})
		return nil
	})
	for _, m := range due {
		start := false
		s.setLink(m.ID, func(l *Link) {
			if !l.busy && !now.Before(l.next) {
				l.busy, start = true, true
				l.next = now.Add(s.pause(m, l.fails))
			}
		})
		if start {
			go func() {
				_, _, _ = s.ReadNow(m.ID) // a failure is kept in the link
				s.setLink(m.ID, func(l *Link) {
					l.busy = false
					if l.fails > 0 && !l.next.IsZero() {
						l.next = now.Add(s.pause(m, l.fails))
					}
				})
			}()
		}
	}
}

// pause is the time to the next reading. A machine that does not answer is
// asked less often, up to once a minute.
func (s *Service) pause(m Machine, fails int) time.Duration {
	wait := time.Duration(m.PollSec) * time.Second
	if fails == 0 {
		return wait
	}
	return min(wait<<min(fails, 6), max(time.Minute, wait))
}

// watchSilence ends the values of pushing machines that have become silent.
func (s *Service) watchSilence(now time.Time) {
	var silent []Machine
	_ = s.db.View(func(tx *store.Tx) error {
		silent = s.machines.List(tx, func(m Machine) bool {
			if m.Status == Closed || m.Kind != ByPush || m.Silence == 0 {
				return false
			}
			last := s.LinkOf(m.ID).Contact
			if last.IsZero() {
				last = s.start
			}
			return now.Sub(last) > time.Duration(m.Silence)*time.Second &&
				s.currents.Count(tx, func(c Current) bool { return c.MachineID == m.ID && c.Quality != Bad }) > 0
		})
		return nil
	})
	for _, m := range silent {
		last := s.LinkOf(m.ID).Contact
		if last.IsZero() {
			last = s.start
		}
		_ = s.db.Update(func(tx *store.Tx) error { return s.lose(tx, m.ID, last, "the machine is silent", nil) })
	}
}

func (s *Service) beat(now time.Time) error {
	return s.db.Update(func(tx *store.Tx) error {
		a, found := s.alive.First(tx, nil)
		a.At = now.UTC()
		if found {
			return s.alive.Update(tx, &a)
		}
		return s.alive.Insert(tx, &a)
	})
}

// noteStop ends all values at the time of the last sign of life, because nobody
// knows what happened until now.
func (s *Service) noteStop() error {
	now := time.Now()
	err := s.db.Update(func(tx *store.Tx) error {
		a, found := s.alive.First(tx, nil)
		if !found {
			a.At = now
		}
		for _, m := range s.machines.List(tx, nil) {
			if err := s.lose(tx, m.ID, a.At, "the hub was not running", nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.beat(now)
}

// prune deletes readings that ended before the days to keep. The last reading
// of each signal stays.
func (s *Service) prune(now time.Time) error {
	return s.db.Update(func(tx *store.Tx) error {
		limit := now.AddDate(0, 0, -int(s.config(tx).KeepDays))
		type key struct {
			machine int64
			signal  string
		}
		last := map[key]Reading{}
		var old []int64
		for _, r := range s.readings.List(tx, nil) {
			k := key{r.MachineID, r.Signal}
			if p, ok := last[k]; ok && r.At.Before(limit) {
				old = append(old, p.ID)
			}
			last[k] = r
		}
		for _, id := range old {
			if err := s.readings.Delete(tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// plain adds a hint to the usual connection problems.
func plain(problem string) string {
	if problem == "" {
		return ""
	}
	problem = strings.TrimRight(problem, ".") + "."
	switch {
	case strings.Contains(problem, "refused"):
		return problem + " Is the OPC UA server on, and is the port right?"
	case strings.Contains(problem, "timeout"), strings.Contains(problem, "timed out"):
		return problem + " Check the network, the firewall and the address."
	}
	return problem
}
