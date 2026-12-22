package opcua

import (
	"crypto/rand"
	"errors"
	"net"
	"net/url"
	"sync"
	"time"
)

// Item is a value that the server offers.
type Item struct {
	Name        string
	Description string
	Unit        string
	Type        uint32 // node ID of the data type: 1 Boolean, 8 Int64, 11 Double, 12 String
	Value       DataValue
}

// Folder is a machine with its values.
type Folder struct {
	Name        string
	Description string
	Items       []Item
}

// Data types that Item.Type can name.
const (
	TypeBool   = 1
	TypeWhole  = 8
	TypeNumber = 11
	TypeText   = 12
)

const (
	serverURI   = "urn:zenvosoft:opc-ua-integration-hub"
	serverSpace = "https://www.zenvosoft.com/opc-ua-integration-hub/machines"
	spaceIndex  = 2

	maxClients  = 50
	maxSessions = 100
	maxPerRead  = 1000
	helloTime   = 10 * time.Second
	idleTime    = 15 * time.Minute
)

// References and types from the OPC UA namespace.
const (
	refOrganizes = 35
	refTypeOf    = 40
	refProperty  = 46
	refComponent = 47
	typeObject   = 58
	typeFolder   = 61
	typeVariable = 63
	typeProperty = 68
	classObjType = 8
	classVarType = 16
	nodeMachines = "Machines"
	timeType     = 294
	stateType    = 852
	statusType   = 862
	statusBody   = 864
)

// superType is the tree of the reference types that the server uses.
var superType = map[uint32]uint32{refOrganizes: 33, refComponent: 44, refProperty: 44, 44: 34, 34: 33, 33: 31, refTypeOf: 32, 32: 31}

// Server offers machines and their values for reading.
type Server struct {
	listener net.Listener
	folders  func() []Folder
	started  time.Time

	mu       sync.Mutex
	conns    map[net.Conn]bool
	sessions map[string]*session // by authentication token
	channels uint32
	closed   bool
}

type session struct {
	id      uint32
	channel uint32
	active  bool
	life    time.Duration
	last    time.Time
	rest    map[string][]reference // open lists of long Browse answers
}

type reference struct {
	kind    uint32
	forward bool
	to      *node
}

type node struct {
	id     NodeID
	class  int32
	name   string
	about  string
	data   uint32 // data type of a variable
	list   bool
	value  DataValue
	refs   []reference
	typeOf uint32
}

// Listen starts a server. folders returns the current machines and values.
func Listen(address string, folders func() []Folder) (*Server, error) {
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	s := &Server{listener: ln, folders: folders, started: time.Now(), conns: map[net.Conn]bool{}, sessions: map[string]*session{}}
	go s.accept()
	return s, nil
}

// Addr is the address the server listens on.
func (s *Server) Addr() net.Addr { return s.listener.Addr() }

// Clients is the number of open sessions.
func (s *Server) Clients() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	return len(s.sessions)
}

// Close stops the server and ends its connections.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
	return s.listener.Close()
}

func (s *Server) accept() {
	for {
		c, err := s.listener.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return
			}
			time.Sleep(100 * time.Millisecond) // for example, too many open files
			continue
		}
		s.mu.Lock()
		if s.closed || len(s.conns) >= maxClients {
			s.mu.Unlock()
			_ = c.Close()
			continue
		}
		s.conns[c] = true
		s.channels++
		id := s.channels
		s.mu.Unlock()
		go func() {
			defer func() {
				_ = recover() // a broken message must not stop the hub
				_ = c.Close()
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
			}()
			p := &peer{server: s, wire: wire{conn: c, channel: id, token: 1}}
			if err := p.serve(); err != nil {
				p.sayError(err)
			}
		}()
	}
}

// expire removes sessions that were not used for longer than agreed. The
// caller holds s.mu.
func (s *Server) expire() {
	for k, x := range s.sessions {
		if time.Since(x.last) > x.life {
			delete(s.sessions, k)
		}
	}
}

// peer is one connected client.
type peer struct {
	wire
	server *Server
	open   bool // the secure channel exists
	url    string
}

// sayError tells the client why the connection ends.
func (p *peer) sayError(err error) {
	var code Status
	if !errors.As(err, &code) {
		return // the connection itself has ended
	}
	var w writer
	w.u32(uint32(code))
	w.str(code.String())
	_ = p.writeFrame("ERR", 'F', w.b)
}

func (p *peer) serve() error {
	if err := deadline(p.conn, helloTime); err != nil {
		return err
	}
	f, err := p.readFrame()
	if err != nil {
		return err
	}
	if f.kind != "HEL" {
		return BadMessageType
	}
	r := &reader{b: f.body}
	r.u32()
	takes := r.u32()
	r.u32()
	r.u32()
	r.u32()
	p.url = r.str()
	if r.err != nil || takes < minBuffer {
		return BadDecoding
	}
	p.sendMax = int(min(takes, bufferSize))
	var w writer
	w.u32(0)
	w.u32(bufferSize)
	w.u32(uint32(p.sendMax))
	w.u32(maxMessage)
	w.u32(maxChunks)
	if err := p.writeFrame("ACK", 'F', w.b); err != nil {
		return err
	}
	for {
		m, err := p.receive()
		if err != nil {
			return err
		}
		if err := deadline(p.conn, idleTime); err != nil {
			return err
		}
		switch m.kind {
		case "CLO":
			return nil
		case "OPN":
			err = p.openChannel(m)
		default:
			if !p.open || m.channel != p.channel || m.token != p.token && m.token+1 != p.token {
				return BadChannelInvalid
			}
			err = p.send("MSG", m.request, p.dispatch(m.body))
		}
		if err != nil {
			return err
		}
	}
}

// requestHead is the part that all requests share.
type requestHead struct {
	auth   NodeID
	handle uint32
}

func (r *reader) requestHead() requestHead {
	h := requestHead{auth: r.node()}
	r.time()
	h.handle = r.u32()
	r.u32()
	r.str()
	r.u32()
	r.extension()
	return h
}

func reply(id uint32, h requestHead, status Status) *writer {
	w := begin(id)
	w.time(time.Now())
	w.u32(h.handle)
	w.u32(uint32(status))
	w.u8(0)   // no diagnostics
	w.i32(-1) // no texts
	w.noExtension()
	return w
}

func (p *peer) openChannel(m message) error {
	if m.policy != policyNone {
		return BadSecurityPolicy
	}
	r := &reader{b: m.body}
	if r.node() != Num(idOpenChannelRequest) {
		return BadMessageType
	}
	h := r.requestHead()
	r.u32()
	renew, mode := r.i32() == 1, r.i32()
	r.str()
	life := r.u32()
	if r.err != nil {
		return BadDecoding
	}
	if mode != 1 {
		return BadSecurityMode
	}
	if renew != p.open || renew && m.channel != p.channel {
		return BadChannelInvalid
	}
	if renew {
		p.token++
	}
	p.open = true
	w := reply(idOpenChannelResponse, h, Good)
	w.u32(0)
	w.u32(p.channel)
	w.u32(p.token)
	w.time(time.Now())
	w.u32(min(max(life, 60_000), uint32(channelLife.Milliseconds())))
	w.i32(-1)
	return p.sendOpen(m.request, w.b)
}

func (p *peer) dispatch(body []byte) []byte {
	r := &reader{b: body}
	id := r.node()
	h := r.requestHead()
	if r.err != nil {
		return reply(idFault, h, BadDecoding).b
	}
	fault := func(s Status) []byte { return reply(idFault, h, s).b }
	switch id {
	case Num(idGetEndpointsRequest):
		w := reply(idGetEndpointsResponse, h, Good)
		w.i32(1)
		p.endpoint(w)
		return w.b
	case Num(idFindServersRequest):
		w := reply(idFindServersResponse, h, Good)
		w.i32(1)
		w.application(p.description())
		return w.b
	case Num(idCreateSessionRequest):
		return p.createSession(r, h)
	}

	s := p.server
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	x := s.sessions[h.auth.Text]
	if x == nil || h.auth.Kind != Opaque {
		return fault(BadSessionInvalid)
	}
	x.last = time.Now()
	switch id {
	case Num(idActivateRequest):
		r.str() // signature
		r.str()
		for range r.count() {
			r.str()
			r.str()
		}
		r.strs()
		token := r.extension()
		if r.err != nil {
			return fault(BadDecoding)
		}
		if token.Type != Num(idAnonymousToken) && !token.Type.Null() {
			return fault(BadIdentityRejected)
		}
		x.active, x.channel = true, p.channel
		w := reply(idActivateResponse, h, Good)
		w.i32(-1)
		w.i32(0)
		w.i32(0)
		return w.b
	case Num(idCloseSessionRequest):
		delete(s.sessions, h.auth.Text)
		return reply(idCloseSessionResponse, h, Good).b
	}
	if !x.active || x.channel != p.channel {
		return fault(BadSessionNotActivated)
	}
	var out []byte
	var status Status
	switch id {
	case Num(idReadRequest):
		out, status = s.read(r, h)
	case Num(idBrowseRequest):
		out, status = s.browse(r, h, x)
	case Num(idBrowseNextRequest):
		out, status = s.browseNext(r, h, x)
	default:
		status = BadServiceUnsupported // writing, calling and subscribing included
	}
	if r.err != nil {
		status = BadDecoding
	}
	if status != Good {
		return fault(status)
	}
	return out
}

func (p *peer) description() application {
	return application{uri: serverURI, product: "https://www.zenvosoft.com", name: "OPC UA Integration Hub", urls: []string{p.address()}}
}

// address is the URL under which the client has reached the server.
func (p *peer) address() string {
	if u, err := url.Parse(p.url); err == nil && u.Scheme == "opc.tcp" && u.Host != "" {
		return "opc.tcp://" + u.Host
	}
	return "opc.tcp://" + p.conn.LocalAddr().String()
}

func (p *peer) endpoint(w *writer) {
	w.str(p.address())
	w.application(p.description())
	w.i32(-1)
	w.i32(1)
	w.str(policyNone)
	w.i32(1)
	w.str("anonymous")
	w.i32(0)
	w.str("")
	w.str("")
	w.str("")
	w.str(transport)
	w.u8(0)
}

func (p *peer) createSession(r *reader, h requestHead) []byte {
	r.application()
	r.str()
	r.str()
	r.str()
	r.str()
	r.str()
	life := r.f64()
	if r.err != nil {
		return reply(idFault, h, BadDecoding).b
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return reply(idFault, h, BadInternal).b
	}
	if !(life >= 10_000) { // also catches "not a number"
		life = 10_000
	}
	life = min(life, float64((2 * time.Hour).Milliseconds()))
	s := p.server
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	if len(s.sessions) >= maxSessions {
		return reply(idFault, h, BadTooManySessions).b
	}
	s.channels++
	x := &session{id: s.channels, last: time.Now(), life: time.Duration(life) * time.Millisecond, rest: map[string][]reference{}}
	s.sessions[string(secret)] = x
	w := reply(idCreateSessionResponse, h, Good)
	w.node(NodeID{Namespace: 1, Kind: Numeric, ID: x.id})
	w.node(NodeID{Kind: Opaque, Text: string(secret)})
	w.f64(life)
	w.i32(-1)
	w.i32(-1)
	w.i32(1)
	p.endpoint(w)
	w.i32(0)
	w.str("")
	w.i32(-1)
	w.u32(maxMessage)
	return w.b
}

// space builds the nodes for one request, so that all values in an answer
// belong together.
func (s *Server) space() map[NodeID]*node {
	now := time.Now()
	all := map[NodeID]*node{}
	add := func(n *node) *node { all[n.id] = n; return n }
	link := func(from *node, kind uint32, to *node) {
		from.refs = append(from.refs, reference{kind, true, to})
		to.refs = append(to.refs, reference{kind, false, from})
	}
	for id, name := range map[uint32]string{typeObject: "BaseObjectType", typeFolder: "FolderType", 2004: "ServerType"} {
		add(&node{id: Num(id), class: classObjType, name: name})
	}
	for id, name := range map[uint32]string{typeVariable: "BaseDataVariableType", typeProperty: "PropertyType", 2138: "ServerStatusType"} {
		add(&node{id: Num(id), class: classVarType, name: name, data: 24})
	}
	folder := func(id uint32, name string) *node {
		return add(&node{id: Num(id), class: ClassObject, name: name, typeOf: typeFolder})
	}
	good := func(v any) DataValue { return DataValue{Value: v, Source: now, Server: now} }
	variable := func(id, data, typeOf uint32, name string, v any) *node {
		_, list := v.([]string)
		return add(&node{id: Num(id), class: ClassVariable, name: name, data: data, list: list, value: good(v), typeOf: typeOf})
	}
	root, objects := folder(84, "Root"), folder(85, "Objects")
	link(root, refOrganizes, objects)
	link(root, refOrganizes, folder(86, "Types"))
	link(root, refOrganizes, folder(87, "Views"))

	server := add(&node{id: Num(2253), class: ClassObject, name: "Server", typeOf: 2004})
	link(objects, refOrganizes, server)
	link(server, refProperty, variable(2254, TypeText, typeProperty, "ServerArray", []string{serverURI}))
	link(server, refProperty, variable(2255, TypeText, typeProperty, "NamespaceArray", []string{"http://opcfoundation.org/UA/", serverURI, serverSpace}))
	var body writer
	body.time(s.started)
	body.time(now)
	body.i32(0) // running
	for _, x := range []string{"https://www.zenvosoft.com", "Zenvosoft", "OPC UA Integration Hub", "", ""} {
		body.str(x)
	}
	body.time(time.Time{})
	body.u32(0)
	body.text("")
	status := variable(2256, statusType, 2138, "ServerStatus", Extension{Type: Num(statusBody), Body: body.b})
	link(server, refComponent, status)
	link(status, refComponent, variable(2257, timeType, typeVariable, "StartTime", s.started))
	link(status, refComponent, variable(2258, timeType, typeVariable, "CurrentTime", now))
	link(status, refComponent, variable(2259, stateType, typeVariable, "State", Int32(0)))

	machines := add(&node{id: Str(spaceIndex, nodeMachines), class: ClassObject, name: nodeMachines, typeOf: typeFolder})
	link(objects, refOrganizes, machines)
	for _, f := range s.folders() {
		m := add(&node{id: Str(spaceIndex, f.Name), class: ClassObject, name: f.Name, about: f.Description, typeOf: typeObject})
		link(machines, refOrganizes, m)
		for _, it := range f.Items {
			it.Value.Server = now
			v := add(&node{id: Str(spaceIndex, f.Name+"/"+it.Name), class: ClassVariable, name: it.Name, about: it.Description, data: it.Type, value: it.Value, typeOf: typeVariable})
			link(m, refComponent, v)
			if it.Unit != "" {
				link(v, refProperty, add(&node{id: Str(spaceIndex, f.Name+"/"+it.Name+"/Unit"), class: ClassVariable, name: "Unit", data: TypeText, value: good(it.Unit), typeOf: typeProperty}))
			}
		}
	}
	for _, n := range all {
		if n.typeOf != 0 {
			n.refs = append(n.refs, reference{refTypeOf, true, all[Num(n.typeOf)]})
		}
	}
	return all
}

func (n *node) browseName() Name { return Name{Namespace: n.id.Namespace, Text: n.name} }

// attribute reads one attribute (part 4, annex A.1).
func (n *node) attribute(id uint32) DataValue {
	bad := DataValue{Status: BadAttributeInvalid}
	switch id {
	case attrNodeID:
		return DataValue{Value: n.id}
	case attrClass:
		return DataValue{Value: Int32(n.class)}
	case attrBrowseName:
		return DataValue{Value: n.browseName()}
	case attrDisplayName:
		return DataValue{Value: Text(n.name)}
	case attrDescription:
		return DataValue{Value: Text(n.about)}
	case 6, 7: // nothing can be written
		return DataValue{Value: UInt32(0)}
	}
	switch n.class {
	case classObjType, classVarType:
		if id == 8 {
			return DataValue{Value: false}
		}
	case ClassObject:
		if id == 12 {
			return DataValue{Value: Byte(0)}
		}
	case ClassVariable:
		switch id {
		case attrValue:
			return n.value
		case 17, 18: // access: only the current value can be read
			return DataValue{Value: Byte(1)}
		case 19:
			return DataValue{Value: float64(0)}
		case 20:
			return DataValue{Value: false}
		}
	}
	if n.class == ClassVariable || n.class == classVarType {
		switch id {
		case 14:
			return DataValue{Value: Num(n.data)}
		case 15:
			if n.list {
				return DataValue{Value: Int32(1)}
			}
			return DataValue{Value: Int32(-1)}
		}
	}
	return bad
}

func (s *Server) read(r *reader, h requestHead) ([]byte, Status) {
	r.f64()
	times, n := r.i32(), r.count()
	if r.err != nil {
		return nil, BadDecoding
	}
	if n == 0 {
		return nil, BadNothingToDo
	}
	if n > maxPerRead {
		return nil, BadTooManyOperations
	}
	all := s.space()
	w := reply(idReadResponse, h, Good)
	w.i32(int32(n))
	for range n {
		id, attr, part, coding := r.node(), r.u32(), r.str(), r.name()
		v := DataValue{Status: BadNodeUnknown}
		if x := all[id]; x != nil {
			v = x.attribute(attr)
			switch {
			case v.Status == BadAttributeInvalid:
			case part != "":
				v = DataValue{Status: BadIndexRange}
			case coding.Text != "" && coding.Text != "Default Binary":
				v = DataValue{Status: BadDataEncoding}
			}
		}
		if times == 1 || times == 3 {
			v.Source = time.Time{}
		}
		if times == 0 || times == 3 {
			v.Server = time.Time{}
		}
		if err := w.dataValue(v); err != nil {
			return nil, BadInternal
		}
	}
	w.i32(0)
	return w.b, Good
}

func covers(want NodeID, subtypes bool, kind uint32) bool {
	if want.Null() || want == Num(kind) {
		return true
	}
	for t := superType[kind]; subtypes && t != 0; t = superType[t] {
		if want == Num(t) {
			return true
		}
	}
	return false
}

func (s *Server) browse(r *reader, h requestHead, x *session) ([]byte, Status) {
	r.node()
	r.time()
	r.u32()
	limit, n := int(r.u32()), r.count()
	if r.err != nil {
		return nil, BadDecoding
	}
	if n == 0 {
		return nil, BadNothingToDo
	}
	if n > maxPerRead {
		return nil, BadTooManyOperations
	}
	if limit <= 0 || limit > maxPerRead {
		limit = maxPerRead
	}
	all := s.space()
	w := reply(idBrowseResponse, h, Good)
	w.i32(int32(n))
	for range n {
		id, direction, kind, subtypes, classes := r.node(), r.i32(), r.node(), r.flag(), r.u32()
		r.u32()
		from := all[id]
		if from == nil {
			w.u32(uint32(BadNodeUnknown))
			w.i32(-1)
			w.i32(0)
			continue
		}
		var list []reference
		for _, ref := range from.refs {
			if covers(kind, subtypes, ref.kind) && (direction == 2 || ref.forward == (direction == 0)) && (classes == 0 || classes&uint32(ref.to.class) != 0) {
				list = append(list, ref)
			}
		}
		x.page(w, list, limit)
	}
	w.i32(0)
	return w.b, Good
}

// page writes up to limit references and keeps the rest for BrowseNext.
func (x *session) page(w *writer, list []reference, limit int) {
	w.u32(uint32(Good))
	if len(list) > limit && len(x.rest) < 20 {
		key := make([]byte, 16)
		_, _ = rand.Read(key)
		x.rest[string(key)] = list[limit:]
		list = list[:limit]
		w.str(string(key))
	} else {
		w.i32(-1)
	}
	w.i32(int32(len(list)))
	for _, ref := range list {
		w.node(Num(ref.kind))
		w.flag(ref.forward)
		w.node(ref.to.id)
		w.name(ref.to.browseName())
		w.text(ref.to.name)
		w.i32(ref.to.class)
		w.node(Num(ref.to.typeOf))
	}
}

func (s *Server) browseNext(r *reader, h requestHead, x *session) ([]byte, Status) {
	release, n := r.flag(), r.count()
	if r.err != nil {
		return nil, BadDecoding
	}
	if n == 0 {
		return nil, BadNothingToDo
	}
	w := reply(idBrowseNextResponse, h, Good)
	w.i32(int32(n))
	for range n {
		key := r.str()
		list, ok := x.rest[key]
		delete(x.rest, key)
		switch {
		case !ok:
			w.u32(uint32(BadContinuationInvalid))
			w.i32(-1)
			w.i32(0)
		case release:
			w.u32(uint32(Good))
			w.i32(-1)
			w.i32(0)
		default:
			x.page(w, list, maxPerRead)
		}
	}
	w.i32(0)
	return w.b, Good
}
