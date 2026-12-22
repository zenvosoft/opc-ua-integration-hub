package opcua

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// Attributes and classes of nodes.
const (
	attrNodeID      = 1
	attrClass       = 2
	attrBrowseName  = 3
	attrDisplayName = 4
	attrDescription = 5
	attrValue       = 13

	ClassObject   = 1
	ClassVariable = 2
	ClassMethod   = 4
)

// Nodes that every server has.
var (
	Root        = Num(84)
	Objects     = Num(85)
	Namespaces  = Num(2255)
	CurrentTime = Num(2258)
)

const channelLife = time.Hour

// Client is a connection with a session. It is not safe for concurrent use.
type Client struct {
	wire
	timeout    time.Duration
	auth       NodeID // proves the session in every request
	request    uint32
	renew      time.Time
	namespaces []string
	endpoints  []Endpoint
	readLimit  int
}

// HostPort takes the address out of opc.tcp://HOST:PORT/PATH.
func HostPort(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "opc.tcp" || u.Hostname() == "" || u.User != nil {
		return "", errors.New("write the address as opc.tcp://HOST:PORT")
	}
	port := u.Port()
	if port == "" {
		port = "4840"
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}

// Endpoints asks a server how it can be reached. This needs no session.
func Endpoints(endpoint string, timeout time.Duration) ([]Endpoint, error) {
	c, err := open(endpoint, timeout)
	if err != nil {
		return nil, err
	}
	defer c.drop()
	w := c.head(idGetEndpointsRequest)
	w.str(endpoint)
	w.i32(0)
	w.i32(0)
	r, err := c.call(w, idGetEndpointsResponse)
	if err != nil {
		return nil, err
	}
	var out []Endpoint
	for range r.count() {
		out = append(out, r.endpoint())
	}
	return out, r.err
}

// Dial connects and opens an anonymous session without message security.
func Dial(endpoint string, timeout, session time.Duration) (*Client, error) {
	c, err := open(endpoint, timeout)
	if err != nil {
		return nil, err
	}
	if err := c.login(endpoint, session); err != nil {
		c.drop()
		return nil, err
	}
	return c, nil
}

func open(endpoint string, timeout time.Duration) (*Client, error) {
	addr, err := HostPort(endpoint)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, err
	}
	c := &Client{wire: wire{conn: conn}, timeout: timeout, readLimit: 500}
	if err := c.hello(endpoint); err != nil {
		c.drop()
		return nil, err
	}
	return c, nil
}

func (c *Client) hello(endpoint string) error {
	if err := deadline(c.conn, c.timeout); err != nil {
		return err
	}
	var w writer
	w.u32(0) // protocol version
	w.u32(bufferSize)
	w.u32(bufferSize)
	w.u32(maxMessage)
	w.u32(maxChunks)
	w.str(endpoint)
	if err := c.writeFrame("HEL", 'F', w.b); err != nil {
		return err
	}
	f, err := c.readFrame()
	if err != nil {
		return err
	}
	r := &reader{b: f.body}
	if f.kind == "ERR" {
		return Status(r.u32())
	}
	if f.kind != "ACK" {
		return errors.New("this is not an OPC UA server")
	}
	r.u32()
	takes := r.u32()
	if r.err != nil || takes < minBuffer {
		return errors.New("the server offers an invalid buffer size")
	}
	c.sendMax = int(min(takes, bufferSize))

	o := c.head(idOpenChannelRequest)
	o.u32(0) // protocol version
	o.i32(0) // issue a token
	o.i32(1) // mode None
	o.i32(-1)
	o.u32(uint32(channelLife.Milliseconds()))
	c.request++
	if err := c.sendOpen(c.request, o.b); err != nil {
		return err
	}
	r, err = c.answer("OPN", idOpenChannelResponse)
	if err != nil {
		return err
	}
	r.u32()
	c.channel, c.token = r.u32(), r.u32()
	r.time()
	life := time.Duration(r.u32()) * time.Millisecond
	// Instead of renewing the token, the client connects again in good time.
	c.renew = time.Now().Add(life * 3 / 4)
	return r.err
}

// head starts a request.
func (c *Client) head(id uint32) *writer {
	w := begin(id)
	w.node(c.auth)
	w.time(time.Now())
	w.u32(c.request + 1)
	w.u32(0)
	w.str("")
	w.u32(uint32(c.timeout.Milliseconds()))
	w.noExtension()
	return w
}

func (c *Client) call(w *writer, want uint32) (*reader, error) {
	if err := deadline(c.conn, c.timeout); err != nil {
		return nil, err
	}
	c.request++
	if err := c.send("MSG", c.request, w.b); err != nil {
		return nil, err
	}
	return c.answer("MSG", want)
}

func (c *Client) answer(kind string, want uint32) (*reader, error) {
	m, err := c.receive()
	if err != nil {
		return nil, err
	}
	if m.kind != kind || m.request != c.request {
		return nil, errors.New("the server answered something that was not asked")
	}
	r := &reader{b: m.body}
	id := r.node()
	r.time()
	r.u32()
	result := Status(r.u32())
	r.diagnostic(0)
	r.strs()
	r.extension()
	if r.err != nil {
		return nil, r.err
	}
	if result.Severity() == "bad" {
		return nil, result
	}
	if id != Num(want) {
		return nil, fmt.Errorf("the server answered with message %s instead of i=%d", id, want)
	}
	return r, nil
}

func (c *Client) login(endpoint string, session time.Duration) error {
	w := c.head(idCreateSessionRequest)
	w.application(application{uri: "urn:zenvosoft:opc-ua-integration-hub:client", product: "https://www.zenvosoft.com", name: "OPC UA Integration Hub", kind: 1})
	w.str("")
	w.str(endpoint)
	w.str("OPC UA Integration Hub")
	w.i32(32) // the nonce has no effect without security, but some servers want one
	w.b = append(w.b, make([]byte, 32)...)
	w.i32(-1)
	w.f64(float64(session.Milliseconds()))
	w.u32(maxMessage)
	r, err := c.call(w, idCreateSessionResponse)
	if err != nil {
		return fmt.Errorf("no session: %w", err)
	}
	r.node()
	c.auth = r.node()
	granted := time.Duration(r.f64()) * time.Millisecond
	r.str()
	r.str()
	for range r.count() {
		c.endpoints = append(c.endpoints, r.endpoint())
	}
	if r.err != nil {
		return r.err
	}
	if granted > 0 && granted < session {
		// The session would end between two readings, so do not count on it.
		c.renew = earlier(c.renew, time.Now().Add(granted*3/4))
	}
	policy := "anonymous"
	for _, e := range c.endpoints {
		if e.Mode == 1 && e.Policy == policyNone {
			if !e.NoLogin {
				return errors.New("the server does not allow anonymous access without message security")
			}
			policy = e.Anonymous
		}
	}
	w = c.head(idActivateRequest)
	w.str("") // no client signature
	w.i32(-1)
	w.i32(0) // no software certificates
	w.i32(0) // no preferred languages
	w.node(Num(idAnonymousToken))
	w.u8(1)
	var token writer
	token.str(policy)
	w.i32(int32(len(token.b)))
	w.b = append(w.b, token.b...)
	w.str("")
	w.i32(-1)
	if _, err := c.call(w, idActivateResponse); err != nil {
		return fmt.Errorf("the session was not accepted: %w", err)
	}
	return c.learn()
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// learn reads the namespace table, which gives the numbers in node IDs a meaning.
func (c *Client) learn() error {
	v, err := c.readRaw([]NodeID{Namespaces}, attrValue)
	if err != nil {
		return err
	}
	list, _ := v[0].Value.([]any)
	for _, x := range list {
		s, _ := x.(string)
		c.namespaces = append(c.namespaces, s)
	}
	return nil
}

// Stale reports that the channel or session ends soon and that the caller
// should connect again.
func (c *Client) Stale() bool { return time.Now().After(c.renew) }

// NamespaceList returns the namespaces of the server.
func (c *Client) NamespaceList() []string { return c.namespaces }

// Durable replaces the namespace number by its name, if the server has told it.
func (c *Client) Durable(n NodeID) NodeID {
	if n.URI == "" && n.Namespace > 0 && int(n.Namespace) < len(c.namespaces) && c.namespaces[n.Namespace] != "" {
		n.URI, n.Namespace = c.namespaces[n.Namespace], 0
	}
	return n
}

// resolve replaces the name of the namespace by its number on this server.
func (c *Client) resolve(n NodeID) (NodeID, bool) {
	if n.URI == "" {
		return n, true
	}
	for i, u := range c.namespaces {
		if u == n.URI {
			n.URI, n.Namespace = "", uint16(i)
			return n, true
		}
	}
	return n, false
}

// Read returns one value per node, in the same order. A node that cannot be
// read has a bad status; an error means that the connection failed.
func (c *Client) Read(nodes []NodeID) ([]DataValue, error) { return c.attribute(nodes, attrValue) }

func (c *Client) attribute(nodes []NodeID, attr uint32) ([]DataValue, error) {
	out := make([]DataValue, len(nodes))
	var ask []NodeID
	var place []int
	for i, n := range nodes {
		r, ok := c.resolve(n)
		if !ok {
			out[i].Status = BadNodeUnknown
			continue
		}
		ask, place = append(ask, r), append(place, i)
	}
	for at := 0; at < len(ask); {
		end := min(at+c.readLimit, len(ask))
		part, err := c.readRaw(ask[at:end], attr)
		var refused Status
		if errors.As(err, &refused) && refused&0xFFFF0000 == BadTooManyOperations && c.readLimit > 1 {
			c.readLimit = max(1, c.readLimit/4) // small controllers allow few nodes per request
			continue
		}
		if err != nil {
			return nil, err
		}
		for i, v := range part {
			out[place[at+i]] = v
		}
		at = end
	}
	return out, nil
}

func (c *Client) readRaw(nodes []NodeID, attr uint32) ([]DataValue, error) {
	w := c.head(idReadRequest)
	w.f64(0) // no cached values
	w.i32(2) // both times
	w.i32(int32(len(nodes)))
	for _, n := range nodes {
		w.node(n)
		w.u32(attr)
		w.str("")
		w.name(Name{})
	}
	r, err := c.call(w, idReadResponse)
	if err != nil {
		return nil, err
	}
	n := r.count()
	out := make([]DataValue, 0, n)
	for range n {
		out = append(out, r.dataValue(0))
	}
	if r.err != nil {
		return nil, r.err
	}
	if len(out) != len(nodes) {
		return nil, fmt.Errorf("the server answered with %d values instead of %d", len(out), len(nodes))
	}
	return out, nil
}

// Node is one entry in the address space of a server.
type Node struct {
	ID      NodeID
	Name    string
	Class   int32
	Value   DataValue // for variables
	Members int       // for arrays, the number of elements
}

// Variable reports whether the node holds a value.
func (n Node) Variable() bool { return n.Class == ClassVariable }

const maxBrowse = 2000

// Browse lists the children of a node, with the values of variables. The list
// ends after 2000 nodes.
func (c *Client) Browse(parent NodeID) ([]Node, error) {
	id, ok := c.resolve(parent)
	if !ok {
		return nil, BadNodeUnknown
	}
	w := c.head(idBrowseRequest)
	w.node(Num(0)) // no view
	w.time(time.Time{})
	w.u32(0)
	w.u32(500) // per answer
	w.i32(1)
	w.node(id)
	w.i32(0)        // forward
	w.node(Num(33)) // hierarchical references ...
	w.flag(true)    // ... and all kinds of them
	w.u32(0)
	w.u32(63)
	r, err := c.call(w, idBrowseResponse)
	seen := map[NodeID]bool{}
	var out []Node
	for {
		if err != nil {
			return nil, err
		}
		if r.count() != 1 {
			return nil, errors.New("the server sent an empty answer")
		}
		status, more := Status(r.u32()), r.str()
		if status.Severity() == "bad" {
			return nil, status
		}
		for range r.count() {
			r.node()
			r.flag()
			n := Node{ID: r.node()}
			browse := r.name()
			n.Name, n.Class = string(r.text()), r.i32()
			r.node()
			if n.Name == "" {
				n.Name = browse.Text
			}
			if !seen[n.ID] {
				seen[n.ID] = true
				out = append(out, n)
			}
		}
		if r.err != nil {
			return nil, r.err
		}
		if more == "" {
			break
		}
		w = c.head(idBrowseNextRequest)
		w.flag(len(out) >= maxBrowse) // give the rest back
		w.i32(1)
		w.str(more)
		r, err = c.call(w, idBrowseNextResponse)
		if len(out) >= maxBrowse {
			break
		}
	}
	return out, c.values(out)
}

func (c *Client) values(nodes []Node) error {
	var ids []NodeID
	var place []int
	for i, n := range nodes {
		if n.Variable() {
			ids, place = append(ids, n.ID), append(place, i)
		}
	}
	list, err := c.Read(ids)
	if err != nil {
		return err
	}
	for i, v := range list {
		n := &nodes[place[i]]
		n.Value = v
		if a, ok := v.Value.([]any); ok {
			n.Members = len(a)
		}
	}
	return nil
}

// Close ends the session politely.
func (c *Client) Close() {
	w := c.head(idCloseSessionRequest)
	w.flag(true)
	if _, err := c.call(w, idCloseSessionResponse); err == nil {
		w = c.head(idCloseChannelRequest)
		c.request++
		_ = c.send("CLO", c.request, w.b)
	}
	c.drop()
}

// drop closes the connection without a word.
func (c *Client) drop() { _ = c.conn.Close() }

// Drop ends a connection that has failed.
func (c *Client) Drop() { c.drop() }

// Show prints a value as people read it.
func Show(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case Text:
		return string(v)
	case Name:
		return v.Text
	case Extension:
		return fmt.Sprintf("structure %s, %d bytes", v.Type, len(v.Body))
	case time.Time:
		if v.IsZero() {
			return ""
		}
		return v.Format(time.RFC3339)
	case []any:
		parts := make([]string, 0, len(v))
		for i, x := range v {
			if i == 10 {
				parts = append(parts, "...")
				break
			}
			parts = append(parts, Show(x))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return fmt.Sprint(v)
}
