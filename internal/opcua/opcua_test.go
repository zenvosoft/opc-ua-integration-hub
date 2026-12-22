package opcua

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"testing"
	"time"
)

// The byte sequences come from the examples in part 6, 5.2.2.
func TestEncodingExamples(t *testing.T) {
	for _, x := range []struct {
		write func(*writer)
		want  string
	}{
		{func(w *writer) { w.i32(1_000_000_000) }, "00ca9a3b"},
		{func(w *writer) { w.str("水Boy") }, "06000000e6b0b4426f79"},
		{func(w *writer) { w.node(Str(1, "Hot水")) }, "03010006000000486f74e6b0b4"},
		{func(w *writer) { w.node(Num(72)) }, "0048"},
		{func(w *writer) { w.node(NodeID{Namespace: 5, Kind: Numeric, ID: 1025}) }, "01050104"},
	} {
		var w writer
		x.write(&w)
		if got := hex.EncodeToString(w.b); got != x.want {
			t.Errorf("got %s, want %s", got, x.want)
		}
	}
	id, err := ParseNodeID("g=72962B91-FA75-4AE6-8D28-B404DC7DAF63")
	var w writer
	w.node(id)
	if want, _ := hex.DecodeString("040000912b967275fae64a8d28b404dc7daf63"); err != nil || !bytes.Equal(w.b, want) {
		t.Errorf("GUID: %x %v", w.b, err)
	}
}

func TestNodeIDText(t *testing.T) {
	for _, s := range []string{"i=2258", "ns=2;s=Spindle.Load=1;x", "ns=4;i=70000", "nsu=urn:a%3Bb;s=T", "g=72962b91-fa75-4ae6-8d28-b404dc7daf63", "ns=1;b=00ff"} {
		n, err := ParseNodeID(s)
		if err != nil || n.String() != s {
			t.Errorf("%s became %s, %v", s, n, err)
		}
		var w writer
		w.node(n)
		if back := (&reader{b: w.b}).node(); n.URI == "" && back != n {
			t.Errorf("%s was read back as %s", s, back)
		}
	}
	for _, s := range []string{"", "Spindle", "ns=2", "ns=x;i=1", "ns=2;i=-1", "ns=70000;i=1", "x=1", "g=12", "nsu=;i=1", "ns=2;s="} {
		if _, err := ParseNodeID(s); err == nil {
			t.Errorf("%q must be refused", s)
		}
	}
}

func TestValues(t *testing.T) {
	now := time.Date(2026, 12, 22, 6, 0, 0, 123456700, time.UTC)
	for _, v := range []any{nil, true, int64(-5), uint64(math.MaxUint64), 0.1, "x", now, Text("y"), Name{2, "z"}, Str(3, "n")} {
		var w writer
		if err := w.dataValue(DataValue{Value: v, Status: UncertainLastUsable, Source: now, Server: now}); err != nil {
			t.Fatal(err)
		}
		r := &reader{b: w.b}
		got := r.dataValue(0)
		if r.err != nil || len(r.b) != 0 || got.Value != v || got.Status != UncertainLastUsable || !got.Source.Equal(now) {
			t.Errorf("%v was read back as %+v, %v", v, got, r.err)
		}
	}
	// Float 0.1, and an array of two UInt16.
	r := &reader{b: []byte{10, 0xcd, 0xcc, 0xcc, 0x3d, 0x85, 2, 0, 0, 0, 1, 0, 2, 0}}
	if a, b := r.variant(0), r.variant(0); a != 0.1 || fmt.Sprint(b) != "[1 2]" || r.err != nil {
		t.Errorf("got %v and %v, %v", a, b, r.err)
	}
}

// A damaged message must give an error and never a panic.
func TestDamagedMessages(t *testing.T) {
	var w writer
	_ = w.dataValue(DataValue{Value: []string{"a", "b"}, Source: time.Now()})
	for cut := range w.b {
		r := &reader{b: w.b[:cut]}
		if r.dataValue(0); r.err == nil {
			t.Errorf("%d bytes were accepted", cut)
		}
	}
	for i := range w.b {
		b := bytes.Clone(w.b)
		b[i] ^= 0xff
		(&reader{b: b}).dataValue(0)
	}
	deep := bytes.Repeat([]byte{tVariant}, 5000)
	if r := (&reader{b: deep}); r.variant(0) != nil || r.err == nil {
		t.Error("endless nesting was accepted")
	}
}

func testServer(t *testing.T, machines int) string {
	t.Helper()
	s, err := Listen("127.0.0.1:0", func() []Folder {
		var out []Folder
		for i := range machines {
			out = append(out, Folder{Name: fmt.Sprintf("M%d", i), Items: []Item{
				{Name: "TEMP", Unit: "°C", Type: TypeNumber, Value: DataValue{Value: 21.5, Source: time.Now()}},
				{Name: "STATE", Type: TypeText, Value: DataValue{Status: BadNoData}},
			}})
		}
		return out
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return "opc.tcp://" + s.Addr().String()
}

func TestClientAndServer(t *testing.T) {
	url := testServer(t, 700)
	list, err := Endpoints(url, time.Second)
	if err != nil || len(list) != 1 || !list[0].Usable() || list[0].PolicyText() != "None" || list[0].URL != url {
		t.Fatalf("endpoints %+v, %v", list, err)
	}
	c, err := Dial(url, 5*time.Second, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	top, err := c.Browse(Objects)
	if err != nil || len(top) != 2 || top[1].Name != "Machines" {
		t.Fatalf("objects %+v, %v", top, err)
	}
	all, err := c.Browse(top[1].ID) // two answers, because one holds 500 at most
	if err != nil || len(all) != 700 {
		t.Fatalf("%d machines, %v", len(all), err)
	}
	values, err := c.Browse(all[3].ID)
	if err != nil || len(values) != 2 || values[0].Value.Value != 21.5 || values[1].Value.Status != BadNoData {
		t.Fatalf("values %+v, %v", values, err)
	}
	fixed := c.Durable(values[0].ID)
	if fixed.String() != "nsu="+serverSpace+";s=M3/TEMP" {
		t.Errorf("durable form %s", fixed)
	}
	nodes := []NodeID{fixed, Str(2, "NONE"), {URI: "urn:other", Kind: String, Text: "M3/TEMP"}, CurrentTime, Num(2256), Str(2, "M3")}
	for range 1300 { // more than the server reads at once, and an answer of many chunks
		nodes = append(nodes, fixed)
	}
	got, err := c.Read(nodes)
	if err != nil || len(got) != len(nodes) {
		t.Fatal(len(got), err)
	}
	if got[0].Value != 21.5 || got[1].Status != BadNodeUnknown || got[2].Status != BadNodeUnknown || got[5].Status != BadAttributeInvalid || got[1305].Value != 21.5 {
		t.Errorf("got %+v", got[:6])
	}
	if now, ok := got[3].Value.(time.Time); !ok || time.Since(now).Abs() > time.Minute {
		t.Errorf("server time %v", got[3].Value)
	}
	if x, ok := got[4].Value.(Extension); !ok || x.Type != Num(statusBody) {
		t.Errorf("server status %v", got[4].Value)
	}
	if _, err := c.Browse(Str(2, "NONE")); err != BadNodeUnknown {
		t.Errorf("unknown node: %v", err)
	}
}

func TestRefusals(t *testing.T) {
	url := testServer(t, 1)
	c, err := Dial(url, 2*time.Second, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer c.drop()
	if _, err := c.call(c.head(673), 676); err != BadServiceUnsupported { // Write
		t.Errorf("writing gave %v", err)
	}
	good := c.auth
	c.auth = NodeID{Kind: Opaque, Text: "guess"}
	if _, err := c.Read([]NodeID{CurrentTime}); err != BadSessionInvalid {
		t.Errorf("a wrong session gave %v", err)
	}
	c.auth = good
	if v, err := c.Read([]NodeID{CurrentTime}); err != nil || v[0].Status != Good {
		t.Errorf("after a refusal: %v %v", v, err)
	}
	addr, _ := HostPort(url)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 100)
	for err == nil { // must be closed, not left hanging
		_, err = conn.Read(buf)
	}
	if e, ok := err.(net.Error); ok && e.Timeout() {
		t.Error("the server keeps a connection that is not OPC UA")
	}
}
