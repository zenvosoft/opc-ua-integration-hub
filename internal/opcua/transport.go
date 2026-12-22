package opcua

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	policyNone = "http://opcfoundation.org/UA/SecurityPolicy#None"
	transport  = "http://opcfoundation.org/UA-Profile/Transport/uatcp-uasc-uabinary"

	bufferSize = 65535
	minBuffer  = 8192
	maxMessage = 8 << 20
	maxChunks  = 256
)

// Numbers of the binary encodings of the messages (part 6, annex A).
const (
	idFault                 = 397
	idFindServersRequest    = 422
	idFindServersResponse   = 425
	idGetEndpointsRequest   = 428
	idGetEndpointsResponse  = 431
	idOpenChannelRequest    = 446
	idOpenChannelResponse   = 449
	idCloseChannelRequest   = 452
	idCreateSessionRequest  = 461
	idCreateSessionResponse = 464
	idActivateRequest       = 467
	idActivateResponse      = 470
	idCloseSessionRequest   = 473
	idCloseSessionResponse  = 476
	idBrowseRequest         = 527
	idBrowseResponse        = 530
	idBrowseNextRequest     = 533
	idBrowseNextResponse    = 536
	idReadRequest           = 631
	idReadResponse          = 634
	idAnonymousToken        = 321
)

// wire is one TCP connection with its secure channel. With policy None the
// channel adds numbering, but neither signatures nor encryption.
type wire struct {
	conn     net.Conn
	sendMax  int // largest chunk the other side accepts
	channel  uint32
	token    uint32
	sequence uint32
}

// frame is one chunk as it arrives.
type frame struct {
	kind  string // HEL, ACK, ERR, OPN, MSG, CLO
	final byte   // F last, C more follow, A aborted
	body  []byte
}

func (w *wire) readFrame() (frame, error) {
	var head [8]byte
	if _, err := io.ReadFull(w.conn, head[:]); err != nil {
		return frame{}, err
	}
	size := binary.LittleEndian.Uint32(head[4:])
	if size < 8 || size > bufferSize {
		return frame{}, fmt.Errorf("this is not OPC UA, or a chunk of %d bytes is too large", size)
	}
	f := frame{kind: string(head[:3]), final: head[3], body: make([]byte, size-8)}
	_, err := io.ReadFull(w.conn, f.body)
	return f, err
}

func (w *wire) writeFrame(kind string, final byte, body []byte) error {
	out := make([]byte, 0, len(body)+8)
	out = append(append(out, kind...), final)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(body)+8))
	_, err := w.conn.Write(append(out, body...))
	return err
}

func (w *wire) next() uint32 {
	w.sequence++
	return w.sequence
}

// send splits a message into chunks that the other side can take.
func (w *wire) send(kind string, request uint32, body []byte) error {
	room := w.sendMax - 24
	for {
		part, final := body, byte('F')
		if len(part) > room {
			part, final = body[:room], 'C'
		}
		var h writer
		h.u32(w.channel)
		h.u32(w.token)
		h.u32(w.next())
		h.u32(request)
		if err := w.writeFrame(kind, final, append(h.b, part...)); err != nil {
			return err
		}
		body = body[len(part):]
		if final == 'F' {
			return nil
		}
	}
}

// sendOpen sends an OpenSecureChannel message, which has its own header.
func (w *wire) sendOpen(request uint32, body []byte) error {
	var h writer
	h.u32(w.channel)
	h.str(policyNone)
	h.i32(-1) // no certificate of the sender
	h.i32(-1) // and none of the receiver
	h.u32(w.next())
	h.u32(request)
	return w.writeFrame("OPN", 'F', append(h.b, body...))
}

// message is a complete message, joined from its chunks.
type message struct {
	kind    string
	request uint32
	channel uint32
	token   uint32
	policy  string // for OPN
	body    []byte
}

func (w *wire) receive() (message, error) {
	var m message
	for chunks := 0; ; chunks++ {
		f, err := w.readFrame()
		if err != nil {
			return m, err
		}
		r := &reader{b: f.body}
		switch f.kind {
		case "ERR":
			code, reason := Status(r.u32()), r.str()
			if reason != "" {
				return m, fmt.Errorf("%w (%s)", code, reason)
			}
			return m, code
		case "OPN":
			m.channel, m.policy = r.u32(), r.str()
			r.str()
			r.str()
		case "MSG", "CLO":
			m.channel, m.token = r.u32(), r.u32()
		default:
			return m, BadMessageType
		}
		r.u32() // sequence number; TCP already keeps the order
		request := r.u32()
		if r.err != nil {
			return m, r.err
		}
		if chunks > 0 && (request != m.request || f.kind != m.kind) {
			return m, errors.New("the chunks of two messages are mixed")
		}
		m.kind, m.request = f.kind, request
		if f.final == 'A' {
			code, reason := Status(r.u32()), r.str()
			return m, fmt.Errorf("the other side broke off: %s %s", code, reason)
		}
		if len(m.body)+len(r.b) > maxMessage || chunks >= maxChunks {
			return m, BadMessageTooLarge
		}
		m.body = append(m.body, r.b...)
		if f.final == 'F' {
			return m, nil
		}
	}
}

// begin starts a message body with the number of its type.
func begin(id uint32) *writer {
	w := &writer{b: make([]byte, 0, 512)}
	w.node(Num(id))
	return w
}

// application describes a program to its partner. kind 0 is a server, 1 a client.
type application struct {
	uri, product, name string
	kind               int32
	urls               []string
}

func (w *writer) application(a application) {
	w.str(a.uri)
	w.str(a.product)
	w.text(a.name)
	w.i32(a.kind)
	w.str("")
	w.str("")
	w.strs(a.urls)
}

func (r *reader) application() application {
	a := application{uri: r.str(), product: r.str(), name: string(r.text()), kind: r.i32()}
	r.str()
	r.str()
	a.urls = r.strs()
	return a
}

// Endpoint is one way to connect to a server.
type Endpoint struct {
	URL       string
	Server    string // name of the application
	Mode      int32  // 1 none, 2 sign, 3 sign and encrypt
	Policy    string
	Anonymous string // policy ID for anonymous access, "" when that is not offered
	NoLogin   bool   // anonymous access is offered
}

// ModeText names the security mode.
func (e Endpoint) ModeText() string {
	return map[int32]string{1: "None", 2: "Sign", 3: "Sign and encrypt"}[e.Mode]
}

// PolicyText is the short name of the security policy.
func (e Endpoint) PolicyText() string {
	for i := len(e.Policy) - 1; i >= 0; i-- {
		if e.Policy[i] == '#' {
			return e.Policy[i+1:]
		}
	}
	return e.Policy
}

// Usable reports whether this package can use the endpoint.
func (e Endpoint) Usable() bool { return e.Mode == 1 && e.Policy == policyNone && e.NoLogin }

func (r *reader) endpoint() Endpoint {
	e := Endpoint{URL: r.str(), Server: r.application().name}
	r.str() // certificate
	e.Mode, e.Policy = r.i32(), r.str()
	for range r.count() {
		id, kind := r.str(), r.i32()
		r.str()
		r.str()
		r.str()
		if kind == 0 {
			e.Anonymous, e.NoLogin = id, true
		}
	}
	r.str()
	r.u8()
	return e
}

func deadline(c net.Conn, d time.Duration) error { return c.SetDeadline(time.Now().Add(d)) }
