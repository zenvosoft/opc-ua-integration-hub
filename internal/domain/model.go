// Package domain turns the data of machines from many vendors into one common
// form: standard signals with fixed names, units and states.
package domain

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/opcua"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/audit"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/store"
)

// Kinds of a standard signal.
const (
	Number = "number"
	Whole  = "whole"
	Bool   = "bool"
	Text   = "text"
	State  = "state" // one of a fixed list of words
)

// Status of a standard. Only a draft can be changed.
const (
	Draft    = "draft"
	Released = "released"
	Retired  = "retired"
)

// Status of a machine.
const (
	Setup  = "setup" // being mapped and checked; not offered to other systems
	Live   = "live"  // offered to other systems
	Closed = "retired"
)

// How the values of a machine arrive.
const (
	ByOPC  = "opcua"
	ByPush = "push"
)

// Quality of a value.
const (
	Good      = "good"
	Uncertain = "uncertain"
	Bad       = "bad"
)

// Settings of the hub.
type Settings struct {
	store.Meta
	Name     string `json:"name"`
	KeepDays int64  `json:"keep_days"`
	Port     int64  `json:"port"` // of the hub's own OPC UA server, 0 = off
}

// Standard is the list of signals that all machines of one type deliver. A
// change to a released standard makes a new revision.
type Standard struct {
	store.Meta
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	Revision   int64     `json:"revision"`
	Status     string    `json:"status"`
	ReleasedBy string    `json:"released_by"`
	ReleasedAt time.Time `json:"released_at"`
}

// Label names a standard with its revision.
func (s Standard) Label() string { return s.Code + " rev. " + strconv.FormatInt(s.Revision, 10) }

// Signal is one value that a standard asks for.
type Signal struct {
	store.Meta
	StandardID  int64    `json:"standard_id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Kind        string   `json:"kind"`
	Unit        string   `json:"unit"`
	States      []string `json:"states"`
	Required    bool     `json:"required"`
	Low         float64  `json:"low"` // plausible range; both 0 = not checked
	High        float64  `json:"high"`
	Deadband    float64  `json:"deadband"` // smaller changes are not recorded
}

// Numeric reports whether the signal is a number.
func (s Signal) Numeric() bool { return s.Kind == Number || s.Kind == Whole }

// Format describes the signal in short: "number in °C" or "state: RUN, IDLE".
func (s Signal) Format() string {
	switch {
	case s.Kind == State:
		return "state: " + strings.Join(s.States, ", ")
	case s.Unit != "":
		return s.Kind + " in " + s.Unit
	}
	return s.Kind
}

// same reports whether the values of two versions of a signal mean the same.
func (s Signal) same(o Signal) bool { return s.Kind == o.Kind && s.Unit == o.Unit }

// Machine is a source of values.
type Machine struct {
	store.Meta
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	Vendor     string    `json:"vendor"`
	Model      string    `json:"model"`
	Area       string    `json:"area"`
	StandardID int64     `json:"standard_id"`
	Kind       string    `json:"kind"`
	Endpoint   string    `json:"endpoint"`
	PollSec    int64     `json:"poll_sec"`
	TimeoutMS  int64     `json:"timeout_ms"`
	Silence    int64     `json:"silence"` // push: seconds without values until they count as lost, 0 = never
	Status     string    `json:"status"`
	LiveBy     string    `json:"live_by"`
	LiveAt     time.Time `json:"live_at"`
	Reason     string    `json:"reason"` // why it was taken out of service
}

// Label is the code with the name.
func (m Machine) Label() string {
	if m.Name == "" {
		return m.Code
	}
	return m.Code + " " + m.Name
}

// Maker is vendor and model in one text.
func (m Machine) Maker() string { return strings.TrimSpace(m.Vendor + " " + m.Model) }

// Connection tells how the values arrive.
func (m Machine) Connection() string {
	if m.Kind == ByOPC {
		return m.Endpoint
	}
	return "sent to the API"
}

// Mapping says where a machine keeps the value of a standard signal and how to
// convert it. Value = (raw × Factor + Offset), then converted from Unit to the
// unit of the signal.
type Mapping struct {
	store.Meta
	MachineID int64   `json:"machine_id"`
	SignalID  int64   `json:"signal_id"`
	Source    string  `json:"source"` // node ID, or the vendor's name in pushed values
	Element   int64   `json:"element"`
	Bit       int64   `json:"bit"` // -1 = the whole value
	Unit      string  `json:"unit"`
	Factor    float64 `json:"factor"`
	Offset    float64 `json:"offset"`
	Words     string  `json:"words"` // vendor value = standard value, one per line; * = all others
	// The last check of the converted value against the machine's own display.
	Checked   bool      `json:"checked"` // compared since the last change, and right
	CheckedBy string    `json:"checked_by"`
	CheckedAt time.Time `json:"checked_at"`
}

// Rule describes the conversion in words.
func (m Mapping) Rule(s Signal) string {
	var p []string
	if m.Element >= 0 {
		p = append(p, "element "+strconv.FormatInt(m.Element, 10))
	}
	if m.Bit >= 0 {
		p = append(p, "bit "+strconv.FormatInt(m.Bit, 10))
	}
	if m.Words != "" {
		p = append(p, strings.ReplaceAll(m.Words, "\n", ", "))
	}
	if s.Numeric() {
		if m.Factor != 1 {
			p = append(p, "× "+number(m.Factor))
		}
		if m.Offset != 0 {
			p = append(p, "+ "+number(m.Offset))
		}
		if m.Unit != "" && m.Unit != s.Unit {
			p = append(p, m.Unit+" to "+s.Unit)
		}
	}
	if len(p) == 0 {
		return "as it is"
	}
	return strings.Join(p, ", ")
}

// Check is one comparison with the display of the machine.
type Check struct {
	store.Meta
	MachineID int64     `json:"machine_id"`
	Signal    string    `json:"signal"`
	At        time.Time `json:"at"`
	By        string    `json:"by"`
	Shown     string    `json:"shown"` // by the machine
	Read      string    `json:"read"`  // by the hub
	Tolerance float64   `json:"tolerance"`
	OK        bool      `json:"ok"`
}

// Value is a converted value. Numbers and bits use N, texts and states T.
type Value struct {
	N float64 `json:"n,omitempty"`
	T string  `json:"t,omitempty"`
}

func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// Show prints a value of the signal without its unit.
func (v Value) Show(s Signal) string {
	switch s.Kind {
	case Bool:
		if v.N != 0 {
			return "true"
		}
		return "false"
	case Text, State:
		return v.T
	}
	return strconv.FormatFloat(v.N, 'f', -1, 64)
}

// Reading is a value that is valid until the next reading of the same signal.
// Readings belong to the name of the signal, so history continues when a
// machine moves to a new revision of its standard.
type Reading struct {
	store.Meta
	MachineID int64     `json:"machine_id"`
	Signal    string    `json:"signal"`
	At        time.Time `json:"at"`
	V         Value     `json:"v"`
	Quality   string    `json:"quality"`
	Problem   string    `json:"problem,omitempty"`
	Raw       string    `json:"raw,omitempty"`
}

// Current is the latest reading of a signal, kept apart for quick access.
type Current struct {
	store.Meta
	MachineID int64     `json:"machine_id"`
	Signal    string    `json:"signal"`
	Since     time.Time `json:"since"`
	V         Value     `json:"v"`
	Quality   string    `json:"quality"`
	Problem   string    `json:"problem,omitempty"`
	Raw       string    `json:"raw,omitempty"`
}

// Usable reports whether the value can be used.
func (c Current) Usable() bool { return c.ID != 0 && c.Quality != Bad }

// Alive is a sign of life, to find the times in which the hub was off.
type Alive struct {
	store.Meta
	At time.Time `json:"at"`
}

// Link is what the hub knows about a connection since it was started.
type Link struct {
	Contact time.Time     // last complete answer
	Problem string        // of the last attempt
	Skew    time.Duration // clock of the machine minus clock of the hub
	Timed   bool          // Skew is known
	fails   int
	next    time.Time
	busy    bool
}

type line struct {
	mu     sync.Mutex
	client *opcua.Client
	key    string
}

// Service holds the rules of the application.
type Service struct {
	// Host is the address on which the hub's own OPC UA server listens.
	Host string

	db        *store.DB
	audit     *audit.Log
	settings  *store.Table[Settings, *Settings]
	standards *store.Table[Standard, *Standard]
	signals   *store.Table[Signal, *Signal]
	machines  *store.Table[Machine, *Machine]
	mappings  *store.Table[Mapping, *Mapping]
	checks    *store.Table[Check, *Check]
	readings  *store.Table[Reading, *Reading]
	currents  *store.Table[Current, *Current]
	alive     *store.Table[Alive, *Alive]

	mu    sync.Mutex // guards the maps
	lines map[int64]*line
	links map[int64]*Link
	heard map[int64]map[string]Heard // last pushed values, by the vendor's names
	start time.Time

	serving sync.Mutex
	server  *opcua.Server
	port    int64
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		Host:      "127.0.0.1",
		db:        db,
		audit:     log,
		settings:  store.NewTable[Settings](db, "settings"),
		standards: store.NewTable[Standard](db, "standards"),
		signals:   store.NewTable[Signal](db, "signals"),
		machines:  store.NewTable[Machine](db, "machines"),
		mappings:  store.NewTable[Mapping](db, "mappings"),
		checks:    store.NewTable[Check](db, "checks"),
		readings:  store.NewTable[Reading](db, "readings"),
		currents:  store.NewTable[Current](db, "currents"),
		alive:     store.NewTable[Alive](db, "alive"),
		lines:     map[int64]*line{},
		links:     map[int64]*Link{},
		heard:     map[int64]map[string]Heard{},
	}
}
