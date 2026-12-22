// Package opcua speaks the part of OPC UA that is needed to read machines and to
// offer values to other systems: UA TCP with binary encoding, security policy
// None, anonymous sessions, and the services Browse and Read. It cannot write.
//
// The numbers in the comments refer to the parts of the OPC UA specification.
package opcua

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Status is an OPC UA status code. The two highest bits hold the severity.
type Status uint32

// Status codes used by this package (part 6, annex A).
const (
	Good                    Status = 0
	UncertainLastUsable     Status = 0x40900000
	BadUnexpected           Status = 0x80010000
	BadInternal             Status = 0x80020000
	BadCommunication        Status = 0x80050000
	BadDecoding             Status = 0x80070000
	BadTimeout              Status = 0x800A0000
	BadServiceUnsupported   Status = 0x800B0000
	BadNothingToDo          Status = 0x800F0000
	BadTooManyOperations    Status = 0x80100000
	BadUserAccessDenied     Status = 0x801F0000
	BadIdentityTokenInvalid Status = 0x80200000
	BadIdentityRejected     Status = 0x80210000
	BadChannelInvalid       Status = 0x80220000
	BadSessionInvalid       Status = 0x80250000
	BadSessionNotActivated  Status = 0x80270000
	BadWaitingForData       Status = 0x80320000
	BadNodeUnknown          Status = 0x80340000
	BadAttributeInvalid     Status = 0x80350000
	BadIndexRange           Status = 0x80360000
	BadDataEncoding         Status = 0x80380000
	BadNotReadable          Status = 0x803A0000
	BadOutOfRange           Status = 0x803C0000
	BadContinuationInvalid  Status = 0x804A0000
	BadSecurityMode         Status = 0x80540000
	BadSecurityPolicy       Status = 0x80550000
	BadTooManySessions      Status = 0x80560000
	BadMessageType          Status = 0x807E0000
	BadMessageTooLarge      Status = 0x80800000
	BadEndpointURL          Status = 0x80830000
	BadConfiguration        Status = 0x80890000
	BadNotConnected         Status = 0x808A0000
	BadDeviceFailure        Status = 0x808B0000
	BadSensorFailure        Status = 0x808C0000
	BadOutOfService         Status = 0x808D0000
	BadNoData               Status = 0x809B0000
)

var statusNames = map[Status]string{
	Good: "Good", UncertainLastUsable: "UncertainLastUsableValue", BadUnexpected: "BadUnexpectedError", BadInternal: "BadInternalError",
	BadCommunication: "BadCommunicationError", BadDecoding: "BadDecodingError", BadTimeout: "BadTimeout",
	BadServiceUnsupported: "BadServiceUnsupported", BadNothingToDo: "BadNothingToDo", BadTooManyOperations: "BadTooManyOperations",
	BadUserAccessDenied: "BadUserAccessDenied", BadIdentityTokenInvalid: "BadIdentityTokenInvalid", BadIdentityRejected: "BadIdentityTokenRejected",
	BadChannelInvalid: "BadSecureChannelIdInvalid", BadSessionInvalid: "BadSessionIdInvalid", BadSessionNotActivated: "BadSessionNotActivated",
	BadWaitingForData: "BadWaitingForInitialData", BadNodeUnknown: "BadNodeIdUnknown", BadAttributeInvalid: "BadAttributeIdInvalid",
	BadIndexRange: "BadIndexRangeInvalid", BadDataEncoding: "BadDataEncodingInvalid", BadNotReadable: "BadNotReadable", BadOutOfRange: "BadOutOfRange",
	BadContinuationInvalid: "BadContinuationPointInvalid", BadSecurityMode: "BadSecurityModeRejected", BadSecurityPolicy: "BadSecurityPolicyRejected",
	BadTooManySessions: "BadTooManySessions", BadMessageType: "BadTcpMessageTypeInvalid", BadMessageTooLarge: "BadTcpMessageTooLarge",
	BadEndpointURL: "BadTcpEndpointUrlInvalid", BadConfiguration: "BadConfigurationError", BadNotConnected: "BadNotConnected",
	BadDeviceFailure: "BadDeviceFailure", BadSensorFailure: "BadSensorFailure", BadOutOfService: "BadOutOfService", BadNoData: "BadNoData",
}

// Severity is "good", "uncertain" or "bad".
func (s Status) Severity() string {
	switch s >> 30 {
	case 0:
		return "good"
	case 1:
		return "uncertain"
	}
	return "bad"
}

func (s Status) String() string {
	if n, ok := statusNames[s&0xFFFF0000]; ok { // the low half holds only flags
		return n
	}
	return fmt.Sprintf("status 0x%08X", uint32(s))
}

func (s Status) Error() string { return "the server answered " + s.String() }

// NodeID kinds.
const (
	Numeric = 'i'
	String  = 's'
	GUID    = 'g'
	Opaque  = 'b'
)

// NodeID identifies a node. URI may replace Namespace, because servers are free
// to number their namespaces anew after a restart or an update.
type NodeID struct {
	Namespace uint16
	URI       string
	Kind      byte // 0 means the null node
	ID        uint32
	Text      string // string identifier, or raw bytes of a GUID or opaque one
}

// Num is a node of the OPC UA namespace itself.
func Num(id uint32) NodeID { return NodeID{Kind: Numeric, ID: id} }

// Str is a node with a string identifier.
func Str(ns uint16, id string) NodeID { return NodeID{Namespace: ns, Kind: String, Text: id} }

// Null reports whether this is the empty node ID.
func (n NodeID) Null() bool {
	return n.Kind == 0 || n.Kind == Numeric && n.ID == 0 && n.Namespace == 0 && n.URI == ""
}

// String prints the usual text form, such as ns=2;s=Spindle.Load, i=2258 or
// nsu=urn:vendor:cnc;i=7.
func (n NodeID) String() string {
	var b strings.Builder
	if n.URI != "" {
		b.WriteString("nsu=" + strings.NewReplacer("%", "%25", ";", "%3B").Replace(n.URI) + ";")
	} else if n.Namespace != 0 {
		fmt.Fprintf(&b, "ns=%d;", n.Namespace)
	}
	switch n.Kind {
	case String:
		b.WriteString("s=" + n.Text)
	case GUID:
		b.WriteString("g=" + guidText(n.Text))
	case Opaque:
		b.WriteString("b=" + hex.EncodeToString([]byte(n.Text)))
	default:
		fmt.Fprintf(&b, "i=%d", n.ID)
	}
	return b.String()
}

func guidText(raw string) string {
	b := []byte(raw)
	if len(b) != 16 {
		return ""
	}
	le := binary.LittleEndian
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", le.Uint32(b), le.Uint16(b[4:]), le.Uint16(b[6:]), b[8:10], b[10:])
}

// ParseNodeID reads the text form. Opaque identifiers are written in hexadecimal.
func ParseNodeID(s string) (NodeID, error) {
	var n NodeID
	rest := strings.TrimSpace(s)
	if v, ok := strings.CutPrefix(rest, "nsu="); ok {
		uri, tail, found := strings.Cut(v, ";")
		if !found || uri == "" {
			return n, errors.New("write nsu=NAMESPACE;s=NAME")
		}
		n.URI, rest = strings.NewReplacer("%3B", ";", "%3b", ";", "%25", "%").Replace(uri), tail
	} else if v, ok := strings.CutPrefix(rest, "ns="); ok {
		num, tail, _ := strings.Cut(v, ";")
		ns, err := strconv.ParseUint(num, 10, 16)
		if err != nil {
			return n, errors.New("the namespace after ns= must be a number up to 65535")
		}
		n.Namespace, rest = uint16(ns), tail
	}
	kind, id, ok := strings.Cut(rest, "=")
	if !ok || id == "" || len(kind) != 1 {
		return n, errors.New("write a node as ns=2;s=NAME or ns=2;i=NUMBER")
	}
	n.Kind = kind[0]
	switch n.Kind {
	case Numeric:
		v, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return n, errors.New("the identifier after i= must be a number")
		}
		n.ID = uint32(v)
	case String:
		if len(id) > 4096 {
			return n, errors.New("the identifier is too long")
		}
		n.Text = id
	case GUID:
		raw, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
		if err != nil || len(raw) != 16 || len(id) != 36 {
			return n, errors.New("the identifier after g= must look like 09087e75-8e5e-499b-954f-f2a9603db28a")
		}
		raw[0], raw[1], raw[2], raw[3] = raw[3], raw[2], raw[1], raw[0]
		raw[4], raw[5] = raw[5], raw[4]
		raw[6], raw[7] = raw[7], raw[6]
		n.Text = string(raw)
	case Opaque:
		raw, err := hex.DecodeString(id)
		if err != nil {
			return n, errors.New("the identifier after b= must be hexadecimal")
		}
		n.Text = string(raw)
	default:
		return n, errors.New("the identifier must start with i=, s=, g= or b=")
	}
	return n, nil
}

// Name is a qualified name.
type Name struct {
	Namespace uint16
	Text      string
}

// Text is a localized text without its language.
type Text string

// Extension is a structured value that is not decoded further.
type Extension struct {
	Type NodeID
	Body []byte
}

// DataValue is a value with its quality and times.
type DataValue struct {
	Value          any // nil, bool, int64, uint64, float64, string, time.Time, Text, NodeID ... or []any
	Status         Status
	Source, Server time.Time
}

// Reading turns all whole numbers into int64 or uint64. These types let the
// server choose a narrower one.
type (
	// Int32 is encoded as Int32.
	Int32 int32
	// Byte is encoded as Byte.
	Byte byte
	// UInt32 is encoded as UInt32.
	UInt32 uint32
)

const (
	maxArray = 100_000
	maxDepth = 8
)

// writer appends the binary encoding of part 6, 5.2. All numbers are little endian.
type writer struct{ b []byte }

func (w *writer) u8(v byte)     { w.b = append(w.b, v) }
func (w *writer) u16(v uint16)  { w.b = binary.LittleEndian.AppendUint16(w.b, v) }
func (w *writer) u32(v uint32)  { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *writer) i32(v int32)   { w.u32(uint32(v)) }
func (w *writer) u64(v uint64)  { w.b = binary.LittleEndian.AppendUint64(w.b, v) }
func (w *writer) f64(v float64) { w.u64(math.Float64bits(v)) }

func (w *writer) flag(v bool) {
	if v {
		w.u8(1)
	} else {
		w.u8(0)
	}
}

// str writes a string. An empty one is written as null, which means the same.
func (w *writer) str(s string) {
	if s == "" {
		w.i32(-1)
		return
	}
	w.i32(int32(len(s)))
	w.b = append(w.b, s...)
}

func (w *writer) strs(list []string) {
	w.i32(int32(len(list)))
	for _, s := range list {
		w.str(s)
	}
}

// Times count 100 ns steps since 1601.
const epochShift = 11_644_473_600

func (w *writer) time(t time.Time) {
	if t.IsZero() {
		w.u64(0)
		return
	}
	w.u64(uint64((t.Unix()+epochShift)*10_000_000 + int64(t.Nanosecond())/100))
}

func (w *writer) node(n NodeID) {
	switch n.Kind {
	case String, Opaque:
		w.u8(map[byte]byte{String: 3, Opaque: 5}[n.Kind])
		w.u16(n.Namespace)
		w.str(n.Text)
	case GUID:
		w.u8(4)
		w.u16(n.Namespace)
		w.b = append(w.b, n.Text...)
	default:
		switch {
		case n.Namespace == 0 && n.ID < 256:
			w.u8(0)
			w.u8(byte(n.ID))
		case n.Namespace < 256 && n.ID < 65536:
			w.u8(1)
			w.u8(byte(n.Namespace))
			w.u16(uint16(n.ID))
		default:
			w.u8(2)
			w.u16(n.Namespace)
			w.u32(n.ID)
		}
	}
}

func (w *writer) name(n Name) { w.u16(n.Namespace); w.str(n.Text) }

func (w *writer) text(s string) {
	if s == "" {
		w.u8(0)
		return
	}
	w.u8(2)
	w.str(s)
}

// noExtension is an empty extension object.
func (w *writer) noExtension() { w.node(Num(0)); w.u8(0) }

// Built-in type numbers (part 6, table 1).
const (
	tBool = iota + 1
	tSByte
	tByte
	tInt16
	tUint16
	tInt32
	tUint32
	tInt64
	tUint64
	tFloat
	tDouble
	tString
	tTime
	tGUID
	tBytes
	tXML
	tNode
	tExpanded
	tStatus
	tName
	tText
	tExtension
	tDataValue
	tVariant
	tDiagnostic
)

func (w *writer) scalar(v any) (byte, error) {
	switch v := v.(type) {
	case bool:
		w.flag(v)
		return tBool, nil
	case Byte:
		w.u8(byte(v))
		return tByte, nil
	case Int32:
		w.i32(int32(v))
		return tInt32, nil
	case UInt32:
		w.u32(uint32(v))
		return tUint32, nil
	case int64:
		w.u64(uint64(v))
		return tInt64, nil
	case uint64:
		w.u64(v)
		return tUint64, nil
	case float64:
		w.f64(v)
		return tDouble, nil
	case string:
		w.str(v)
		return tString, nil
	case time.Time:
		w.time(v)
		return tTime, nil
	case NodeID:
		w.node(v)
		return tNode, nil
	case Name:
		w.name(v)
		return tName, nil
	case Text:
		w.text(string(v))
		return tText, nil
	case Extension:
		w.node(v.Type)
		w.u8(1)
		w.str(string(v.Body))
		return tExtension, nil
	}
	return 0, fmt.Errorf("a value of type %T cannot be sent", v)
}

func (w *writer) variant(v any) error {
	if v == nil {
		w.u8(0)
		return nil
	}
	at := len(w.b)
	w.u8(0)
	list, isList := v.([]string)
	if isList {
		w.b[at] = tString | 0x80
		w.strs(list)
		return nil
	}
	kind, err := w.scalar(v)
	w.b[at] = kind
	return err
}

func (w *writer) dataValue(v DataValue) error {
	at := len(w.b)
	w.u8(0)
	mask := byte(0)
	if v.Value != nil {
		mask |= 1
		if err := w.variant(v.Value); err != nil {
			return err
		}
	}
	if v.Status != Good {
		mask |= 2
		w.u32(uint32(v.Status))
	}
	if !v.Source.IsZero() {
		mask |= 4
		w.time(v.Source)
	}
	if !v.Server.IsZero() {
		mask |= 8
		w.time(v.Server)
	}
	w.b[at] = mask
	return nil
}

var errShort = errors.New("the message ends too early")

// reader decodes. After the first error all results are zero.
type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err == nil && (n < 0 || n > len(r.b)) {
		r.err = errShort
	}
	if r.err != nil {
		return make([]byte, min(max(n, 0), 16))
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *reader) u8() byte     { return r.take(1)[0] }
func (r *reader) u16() uint16  { return binary.LittleEndian.Uint16(r.take(2)) }
func (r *reader) u32() uint32  { return binary.LittleEndian.Uint32(r.take(4)) }
func (r *reader) i32() int32   { return int32(r.u32()) }
func (r *reader) u64() uint64  { return binary.LittleEndian.Uint64(r.take(8)) }
func (r *reader) f64() float64 { return math.Float64frombits(r.u64()) }
func (r *reader) flag() bool   { return r.u8() != 0 }

func (r *reader) str() string {
	n := r.i32()
	if n <= 0 || r.err != nil {
		return ""
	}
	if int(n) > len(r.b) {
		r.err = errShort
		return ""
	}
	return string(r.take(int(n)))
}

// count reads an array length. Every element takes at least one byte.
func (r *reader) count() int {
	n := r.i32()
	if r.err != nil || n <= 0 {
		return 0
	}
	if int(n) > maxArray || int(n) > len(r.b) {
		r.err = errors.New("the message holds a list with an impossible length")
		return 0
	}
	return int(n)
}

func (r *reader) strs() []string {
	n := r.count()
	out := make([]string, 0, n)
	for range n {
		out = append(out, r.str())
	}
	return out
}

func (r *reader) time() time.Time {
	v := int64(r.u64())
	if v <= 0 || v == math.MaxInt64 {
		return time.Time{}
	}
	return time.Unix(v/10_000_000-epochShift, v%10_000_000*100).UTC()
}

func (r *reader) node() NodeID {
	head := r.u8()
	n := NodeID{Kind: Numeric}
	switch head & 0x3F {
	case 0:
		n.ID = uint32(r.u8())
	case 1:
		n.Namespace, n.ID = uint16(r.u8()), uint32(r.u16())
	case 2:
		n.Namespace, n.ID = r.u16(), r.u32()
	case 3:
		n.Namespace, n.Kind, n.Text = r.u16(), String, r.str()
	case 4:
		n.Namespace, n.Kind, n.Text = r.u16(), GUID, string(r.take(16))
	case 5:
		n.Namespace, n.Kind, n.Text = r.u16(), Opaque, r.str()
	default:
		if r.err == nil {
			r.err = fmt.Errorf("unknown node ID encoding %#x", head)
		}
	}
	if head&0x80 != 0 { // only in expanded node IDs
		n.URI = r.str()
	}
	if head&0x40 != 0 {
		r.u32() // number of another server
	}
	return n
}

func (r *reader) name() Name { return Name{Namespace: r.u16(), Text: r.str()} }

func (r *reader) text() Text {
	mask := r.u8()
	if mask&1 != 0 {
		r.str()
	}
	if mask&2 != 0 {
		return Text(r.str())
	}
	return ""
}

func (r *reader) extension() Extension {
	x := Extension{Type: r.node()}
	if r.u8() != 0 {
		x.Body = []byte(r.str())
	}
	return x
}

func (r *reader) diagnostic(depth int) {
	mask := r.u8()
	for _, bit := range []byte{1, 2, 4, 8} {
		if mask&bit != 0 {
			r.i32()
		}
	}
	if mask&0x10 != 0 {
		r.str()
	}
	if mask&0x20 != 0 {
		r.u32()
	}
	if mask&0x40 != 0 && r.deeper(depth) {
		r.diagnostic(depth + 1)
	}
}

func (r *reader) diagnostics() {
	for range r.count() {
		r.diagnostic(0)
	}
}

func (r *reader) deeper(depth int) bool {
	if depth >= maxDepth && r.err == nil {
		r.err = errors.New("the message is nested too deeply")
	}
	return r.err == nil
}

func (r *reader) scalar(kind byte, depth int) any {
	switch kind {
	case tBool:
		return r.flag()
	case tSByte:
		return int64(int8(r.u8()))
	case tByte:
		return int64(r.u8())
	case tInt16:
		return int64(int16(r.u16()))
	case tUint16:
		return int64(r.u16())
	case tInt32:
		return int64(r.i32())
	case tUint32:
		return int64(r.u32())
	case tInt64:
		return int64(r.u64())
	case tUint64:
		return r.u64()
	case tFloat:
		// Through text, so that 0.1 stays 0.1 and does not become 0.10000000149.
		v, _ := strconv.ParseFloat(strconv.FormatFloat(float64(math.Float32frombits(r.u32())), 'g', -1, 32), 64)
		return v
	case tDouble:
		return r.f64()
	case tString, tXML:
		return r.str()
	case tTime:
		return r.time()
	case tGUID:
		return guidText(string(r.take(16)))
	case tBytes:
		return hex.EncodeToString([]byte(r.str()))
	case tNode, tExpanded:
		return r.node()
	case tStatus:
		return int64(r.u32())
	case tName:
		return r.name()
	case tText:
		return r.text()
	case tExtension:
		return r.extension()
	case tDataValue:
		if r.deeper(depth) {
			return r.dataValue(depth + 1).Value
		}
	case tVariant:
		if r.deeper(depth) {
			return r.variant(depth + 1)
		}
	case tDiagnostic:
		r.diagnostic(depth)
	default:
		if r.err == nil {
			r.err = fmt.Errorf("unknown value type %d", kind)
		}
	}
	return nil
}

func (r *reader) variant(depth int) any {
	head := r.u8()
	kind := head & 0x3F
	if kind == 0 {
		return nil
	}
	if head&0x80 == 0 {
		return r.scalar(kind, depth)
	}
	n := r.count()
	out := make([]any, 0, n)
	for i := 0; i < n && r.err == nil; i++ {
		out = append(out, r.scalar(kind, depth))
	}
	if head&0x40 != 0 { // sizes of a matrix, whose elements stay in one row
		for range r.count() {
			r.i32()
		}
	}
	return out
}

func (r *reader) dataValue(depth int) DataValue {
	var v DataValue
	mask := r.u8()
	if mask&0x01 != 0 {
		v.Value = r.variant(depth)
	}
	if mask&0x02 != 0 {
		v.Status = Status(r.u32())
	}
	if mask&0x04 != 0 {
		v.Source = r.time()
	}
	if mask&0x10 != 0 {
		r.u16() // finer than 100 ns
	}
	if mask&0x08 != 0 {
		v.Server = r.time()
	}
	if mask&0x20 != 0 {
		r.u16()
	}
	return v
}
