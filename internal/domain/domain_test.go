package domain

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/opcua"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/audit"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/store"
)

func TestConvert(t *testing.T) {
	for _, x := range []struct {
		v        float64
		from, to string
		want     float64
	}{
		{212, "°F", "°C", 100}, {0, "°C", "°F", 32}, {273.15, "K", "°C", 0}, {100, "psi", "bar", 6.89475729317},
		{1, "in", "mm", 25.4}, {100, "in/min", "mm/min", 2540}, {1, "MWh", "kWh", 1000}, {3.6, "MJ", "kWh", 1},
		{0.5, "ratio 0-1", "%", 50}, {90, "min", "h", 1.5}, {60, "m³/h", "l/min", 1000}, {5, "", "bar", 5}, {7, "Stk", "Stk", 7},
	} {
		got, err := Convert(x.v, x.from, x.to)
		if err != nil || math.Abs(got-x.want) > 1e-9 {
			t.Errorf("%v %s in %s = %v, want %v (%v)", x.v, x.from, x.to, got, x.want, err)
		}
	}
	if _, err := Convert(1, "bar", "°C"); err == nil {
		t.Error("pressure became temperature")
	}
	// Going there and back gives the same number for every pair.
	for _, a := range units {
		for _, b := range units {
			if a.dimension != b.dimension {
				continue
			}
			there, _ := Convert(12.5, a.name, b.name)
			if back, err := Convert(there, b.name, a.name); err != nil || math.Abs(back-12.5) > 1e-6 {
				t.Errorf("%s to %s and back: %v, %v", a.name, b.name, back, err)
			}
		}
	}
}

func TestApply(t *testing.T) {
	plain := Mapping{Element: -1, Bit: -1, Factor: 1}
	with := func(fn func(*Mapping)) Mapping { m := plain; fn(&m); return m }
	state := Signal{Kind: State, States: []string{"RUN", "IDLE", "FAULT"}}
	temp := Signal{Kind: Number, Unit: "°C", Low: -20, High: 150}
	for name, x := range map[string]struct {
		m    Mapping
		s    Signal
		in   any
		want Value
		bad  bool
	}{
		"scale and unit":  {with(func(m *Mapping) { m.Factor, m.Offset, m.Unit = 0.1, 2, "°F" }), temp, int64(2100), Value{N: 100}, false},
		"implausible":     {plain, temp, 900.0, Value{}, true},
		"text number":     {plain, temp, " 21.5 ", Value{N: 21.5}, false},
		"no number":       {plain, temp, "warm", Value{}, true},
		"not a number":    {plain, temp, math.NaN(), Value{}, true},
		"large counter":   {plain, Signal{Kind: Whole}, int64(1234567890123456), Value{N: 1234567890123456}, false},
		"translated":      {with(func(m *Mapping) { m.Words = "3=RUN\n*=IDLE" }), state, int64(3), Value{T: "RUN"}, false},
		"all others":      {with(func(m *Mapping) { m.Words = "3=RUN\n*=IDLE" }), state, int64(9), Value{T: "IDLE"}, false},
		"untranslated":    {with(func(m *Mapping) { m.Words = "3=RUN" }), state, int64(9), Value{}, true},
		"state as it is":  {plain, state, "run", Value{T: "RUN"}, false},
		"foreign state":   {plain, state, "WARMUP", Value{}, true},
		"bit on":          {with(func(m *Mapping) { m.Bit = 3 }), Signal{Kind: Bool}, int64(8), Value{N: 1}, false},
		"bit off":         {with(func(m *Mapping) { m.Bit = 2 }), Signal{Kind: Bool}, int64(8), Value{}, false},
		"bit to state":    {with(func(m *Mapping) { m.Bit = 3; m.Words = "1=FAULT\n0=RUN" }), state, int64(8), Value{T: "FAULT"}, false},
		"bit of a text":   {with(func(m *Mapping) { m.Bit = 3 }), Signal{Kind: Bool}, "abc", Value{}, true},
		"inverted":        {with(func(m *Mapping) { m.Words = "true=false\nfalse=true" }), Signal{Kind: Bool}, true, Value{}, false},
		"element":         {with(func(m *Mapping) { m.Element = 1 }), Signal{Kind: Text}, []any{"a", "b"}, Value{T: "b"}, false},
		"missing element": {with(func(m *Mapping) { m.Element = 2 }), Signal{Kind: Text}, []any{"a", "b"}, Value{}, true},
		"whole list":      {plain, Signal{Kind: Text}, []any{"a"}, Value{}, true},
		"empty":           {plain, Signal{Kind: Text}, nil, Value{}, true},
	} {
		got := x.m.Apply(x.s, Input{Value: x.in, Quality: Good})
		if got.V != x.want || (got.Quality == Bad) != x.bad {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if r := plain.Apply(temp, Input{Value: 5.0, Quality: Uncertain, Problem: "x"}); r.Quality != Uncertain || r.V.N != 5 {
		t.Errorf("uncertain: %+v", r)
	}
}

func testService(t *testing.T) *Service {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, audit.New(db))
	if err := db.Load(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setUp(t *testing.T, s *Service, kind, endpoint string) int64 {
	t.Helper()
	std, err := s.SaveStandard("me", 0, "cnc", "CNC")
	must(t, err)
	_, err = s.ImportSignals("me", std, "STATE,state,,yes,RUN|IDLE\nTEMP,number,°C,no,,-20,150,0.5")
	must(t, err)
	must(t, s.Release("me", std))
	id, err := s.SaveMachine("me", 0, Machine{Code: "M1", StandardID: std, Kind: kind, Endpoint: endpoint, PollSec: 1, TimeoutMS: 2000})
	must(t, err)
	return id
}

// A machine can only go live when its values have been compared, and the time
// per state adds up.
func TestStateTimes(t *testing.T) {
	s := testService(t)
	id := setUp(t, s, ByPush, "")
	page, err := s.MachinePage(id)
	must(t, err)
	must(t, s.SaveMapping("me", 0, id, Mapping{SignalID: page.Rows[0].Signal.ID, Source: "st", Element: -1, Bit: -1, Factor: 1, Words: "2=RUN\n1=IDLE"}))
	if s.GoLive("me", id) == nil {
		t.Error("went live without a comparison")
	}
	start := time.Now().Add(-4 * time.Hour).UTC().Truncate(time.Second)
	for i, v := range []float64{2, 1, 7, 2} { // one hour each; 7 has no translation
		_, err := s.Push("m1", start.Add(time.Duration(i)*time.Hour), map[string]any{"st": v})
		must(t, err)
	}
	_, usage, err := s.Report(start, start.Add(4*time.Hour))
	must(t, err)
	if len(usage) != 1 || usage[0].States[0].Time != 2*time.Hour || usage[0].States[1].Time != time.Hour || math.Abs(usage[0].States[0].Percent-200.0/3) > 1e-9 {
		t.Errorf("usage %+v", usage)
	}
	quality, _, err := s.Report(start, start.Add(4*time.Hour))
	must(t, err)
	if quality[0].Percent() != 75 || quality[0].Gaps != 1 || quality[0].Worst != "STATE" {
		t.Errorf("quality %+v %v", quality[0], quality[0].Percent())
	}
	page, err = s.MachinePage(id)
	must(t, err)
	if c, err := s.Compare("me", page.Rows[0].Map.ID, "idle", "", 0); err != nil || c.OK {
		t.Errorf("wrong display accepted: %+v %v", c, err)
	}
	if c, err := s.Compare("me", page.Rows[0].Map.ID, "run", "", 0); err != nil || !c.OK {
		t.Errorf("right display refused: %+v %v", c, err)
	}
	must(t, s.GoLive("me", id))
	if f := s.Offered(); len(f) != 1 || f[0].Items[0].Value.Value != "RUN" {
		t.Errorf("offered %+v", f)
	}
}

// The whole way from a foreign server into the standard form, including the
// loss of the connection.
func TestReadServer(t *testing.T) {
	value := opcua.DataValue{Value: 212.0}
	srv, err := opcua.Listen("127.0.0.1:0", func() []opcua.Folder {
		return []opcua.Folder{{Name: "X", Items: []opcua.Item{{Name: "T", Type: opcua.TypeNumber, Value: value}}}}
	})
	must(t, err)
	s := testService(t)
	id := setUp(t, s, ByOPC, "opc.tcp://"+srv.Addr().String())
	nodes, err := s.Browse(id, "ns=2;s=X")
	must(t, err)
	page, err := s.MachinePage(id)
	must(t, err)
	must(t, s.SaveMapping("me", 0, id, Mapping{SignalID: page.Rows[1].Signal.ID, Source: nodes[0].ID.String(), Element: -1, Bit: -1, Factor: 1, Unit: "°F"}))
	if good, all, err := s.ReadNow(id); good != 1 || all != 1 || err != nil {
		t.Fatal(good, all, err)
	}
	page, _ = s.MachinePage(id)
	if got := page.Rows[1].Show(); got != "100 °C" {
		t.Errorf("got %q", got)
	}
	if c, err := s.Compare("me", page.Rows[1].Map.ID, "213", "°F", 1); err != nil || !c.OK {
		t.Errorf("213 °F within 1 °F: %+v %v", c, err)
	}
	if _, err := s.Compare("me", page.Rows[1].Map.ID, "212", "°F", 0.1); err == nil {
		t.Error("a tolerance below the deadband was accepted")
	}
	must(t, srv.Close())
	if _, _, err := s.ReadNow(id); err == nil {
		t.Error("a closed server was read")
	}
	page, _ = s.MachinePage(id)
	if page.Rows[1].Now.Quality != Bad || page.Good != 0 {
		t.Errorf("after the loss: %+v", page.Rows[1].Now)
	}
}
