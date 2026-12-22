package handlers

import (
	"fmt"
	"strconv"

	"zenvosoft.com/opc-ua-integration-hub/internal/domain"
	"zenvosoft.com/opc-ua-integration-hub/internal/opcua"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/web"
)

var (
	kinds    = []web.Option{{Value: domain.ByOPC, Label: "The hub reads its OPC UA server"}, {Value: domain.ByPush, Label: "A program sends the values to the API"}}
	statuses = []web.Option{{Value: domain.Setup, Label: "Being set up"}, {Value: domain.Live, Label: "Live"}, {Value: domain.Closed, Label: "Retired"}}
)

type machineListPage struct {
	F        *web.Form
	Statuses []web.Option
	Rows     []domain.MachineRow
	Pager    web.Pager
}

func (s *server) machineList(c *web.Ctx) error {
	board, err := s.svc.Board()
	if err != nil {
		return err
	}
	d := machineListPage{F: filled(c, "q", "status"), Statuses: statuses}
	var rows []domain.MachineRow
	for _, m := range board {
		if st := d.F.Get("status"); (st == "" && m.Status != domain.Closed || st == m.Status) && has(m.Label()+" "+m.Maker()+" "+m.Area+" "+m.Standard.Code, d.F.Get("q")) {
			rows = append(rows, m)
		}
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 50)
	return c.Render("machines", "Machines", d)
}

type machinePage struct {
	domain.MachinePage
	Standards []web.Option // that the machine could move to
	Sources   []web.Option // machines with mappings to copy
	F         *web.Form
}

func (s *server) released(except int64) ([]web.Option, error) {
	list, err := s.svc.Standards()
	var out []web.Option
	for _, x := range list {
		if x.Status == domain.Released && x.ID != except {
			out = append(out, web.Option{Value: whole(x.ID), Label: x.Label() + " " + x.Name})
		}
	}
	return out, err
}

func (s *server) machineView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	d := machinePage{F: web.NewForm(nil)}
	if d.MachinePage, err = s.svc.MachinePage(id); err != nil {
		return err
	}
	if d.Standards, err = s.released(d.StandardID); err != nil {
		return err
	}
	for _, m := range d.Similar {
		d.Sources = append(d.Sources, web.Option{Value: whole(m.ID), Label: m.Label() + " " + m.Maker()})
	}
	return c.Render("machine", d.Code, d)
}

type machineForm struct {
	recordForm
	New       bool
	Kinds     []web.Option
	Standards []web.Option
}

func (s *server) machineData(f *web.Form, id int64) (machineForm, error) {
	if id != 0 {
		return machineForm{recordForm: recordForm{f, "Edit machine", path("/machines/%d/edit", id), path("/machines/%d", id)}, Kinds: kinds}, nil
	}
	list, err := s.released(0)
	return machineForm{recordForm{f, "Add machine", "/machines/new", "/machines"}, true, kinds, list}, err
}

func (s *server) machineNew(c *web.Ctx) error {
	d, err := s.machineData(web.NewForm(map[string]string{"kind": domain.ByOPC, "poll_sec": "5", "timeout_ms": "3000", "silence": "300"}), 0)
	if err != nil {
		return err
	}
	return c.Render("machine_form", d.Title, d)
}

func (s *server) machineEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, err := s.svc.MachineByID(id)
	if err != nil {
		return err
	}
	d, err := s.machineData(web.NewForm(map[string]string{
		"code": m.Code, "name": m.Name, "vendor": m.Vendor, "model": m.Model, "area": m.Area, "kind": m.Kind, "endpoint": m.Endpoint,
		"poll_sec": whole(m.PollSec), "timeout_ms": whole(m.TimeoutMS), "silence": whole(m.Silence),
	}), id)
	if err != nil {
		return err
	}
	return c.Render("machine_form", d.Title, d)
}

func (s *server) machineSave(c *web.Ctx) error {
	var id int64
	if c.R.PathValue("id") != "" {
		var err error
		if id, err = c.PathID(); err != nil {
			return err
		}
	}
	f := c.Form()
	m := domain.Machine{
		Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 100, false),
		Vendor: f.Text("vendor", "Vendor", 60, false), Model: f.Text("model", "Model", 60, false), Area: f.Text("area", "Area", 60, false),
		Kind: f.Choice("kind", "Connection", kinds, true), Endpoint: f.Text("endpoint", "Endpoint", 300, false),
		PollSec: f.Int("poll_sec", "Seconds between readings", 0, 3600, false), TimeoutMS: f.Int("timeout_ms", "Timeout", 0, 15000, false),
		Silence: f.Int("silence", "Seconds without values", 0, 86400, false),
	}
	if id == 0 {
		m.StandardID = f.ID("standard_id", "Standard", true)
	}
	if f.OK() {
		saved, err := s.svc.SaveMachine(c.Actor(), id, m)
		if err == nil {
			return c.Redirect(path("/machines/%d", saved), "ok", "Machine saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := s.machineData(f, id)
	if err != nil {
		return err
	}
	return c.RenderInvalid("machine_form", d.Title, d)
}

func (s *server) machineRead(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	good, all, err := s.svc.ReadNow(id)
	if err != nil {
		return err
	}
	return c.Redirect(path("/machines/%d", id), "ok", fmt.Sprintf("Read %d values, %d of them usable.", all, good))
}

func (s *server) machineLive(c *web.Ctx) error {
	return s.act(c, "The machine is live. Other systems can read it now.", s.svc.GoLive)
}

func (s *server) machineReturn(c *web.Ctx) error {
	return s.act(c, "The machine is being set up again.", s.svc.Return)
}

func (s *server) act(c *web.Ctx, done string, fn func(string, int64) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := fn(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect(path("/machines/%d", id), "ok", done)
}

func (s *server) withReason(c *web.Ctx, done string, fn func(string, int64, string) error) error {
	f := c.Form()
	reason := f.Text("reason", "Reason", 300, true)
	if err := formFault(f); err != nil {
		return err
	}
	return s.act(c, done, func(actor string, id int64) error { return fn(actor, id, reason) })
}

func (s *server) machineTakeOut(c *web.Ctx) error {
	return s.withReason(c, "The machine is no longer offered to other systems.", s.svc.TakeOut)
}

func (s *server) machineRetire(c *web.Ctx) error {
	return s.withReason(c, "The machine is retired. Its history stays.", s.svc.Retire)
}

func (s *server) machineStandard(c *web.Ctx) error {
	f := c.Form()
	to := f.ID("standard_id", "Standard", true)
	if err := formFault(f); err != nil {
		return err
	}
	return s.act(c, "Standard changed.", func(actor string, id int64) error { return s.svc.MoveTo(actor, id, to) })
}

func (s *server) machineCopy(c *web.Ctx) error {
	f := c.Form()
	from := f.ID("from", "Machine", true)
	if err := formFault(f); err != nil {
		return err
	}
	return s.act(c, "Mappings copied. Compare each value with the machine before it goes live.", func(actor string, id int64) error {
		_, err := s.svc.CopyMappings(actor, id, from)
		return err
	})
}

type connectionPage struct {
	Machine domain.Machine
	domain.Connection
}

func (s *server) connection(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	d := connectionPage{}
	if d.Machine, err = s.svc.MachineByID(id); err != nil {
		return err
	}
	if d.Connection, err = s.svc.TestConnection(id); err != nil {
		return err
	}
	return c.Render("connection", "Connection of "+d.Machine.Code, d)
}

type browsePage struct {
	Machine domain.Machine
	F       *web.Form
	Nodes   []nodeRow
	Pager   web.Pager
	Heard   []domain.Heard
	Editing bool
}

type nodeRow struct {
	opcua.Node
	Text   string
	Member bool // a list, whose elements can be mapped
}

func (s *server) browse(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	d := browsePage{F: filled(c, "node")}
	if d.Machine, err = s.svc.MachineByID(id); err != nil {
		return err
	}
	d.Editing = d.Machine.Status == domain.Setup
	if d.Machine.Kind == domain.ByPush {
		d.Heard = s.svc.HeardFrom(id)
		return c.Render("browse", "Values of "+d.Machine.Code, d)
	}
	nodes, err := s.svc.Browse(id, d.F.Get("node"))
	if err != nil && !d.F.Absorb(err) {
		return err
	}
	rows := make([]nodeRow, 0, len(nodes))
	for _, n := range nodes {
		rows = append(rows, nodeRow{n, short(opcua.Show(n.Value.Value)), n.Members > 0})
	}
	d.Nodes, d.Pager = web.Paginate(c, rows, 100)
	return c.Render("browse", "Address space of "+d.Machine.Code, d)
}

func short(s string) string {
	if r := []rune(s); len(r) > 100 {
		return string(r[:100]) + "..."
	}
	return s
}

type mappingForm struct {
	recordForm
	Machine domain.Machine
	Signals []web.Option
	Units   []web.Option
	Detail  []domain.Signal // to look up units and states
	Signal  domain.Signal   // when editing
	Edit    int64
}

func (s *server) mappingData(f *web.Form, machine int64) (mappingForm, error) {
	d := mappingForm{recordForm: recordForm{f, "Map a signal", path("/machines/%d/mappings/new", machine), path("/machines/%d", machine)}}
	page, err := s.svc.MachinePage(machine)
	if err != nil {
		return d, err
	}
	d.Machine = page.Machine
	for _, r := range page.Rows {
		if !r.Mapped() {
			label := r.Signal.Name + ", " + r.Signal.Format()
			if r.Signal.Required {
				label += " (required)"
			}
			d.Signals = append(d.Signals, web.Option{Value: whole(r.Signal.ID), Label: short(label)})
			d.Detail = append(d.Detail, r.Signal)
		}
	}
	for _, u := range domain.UnitNames() {
		d.Units = append(d.Units, web.Option{Value: u, Label: u})
	}
	return d, nil
}

func (s *server) mappingNew(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := filled(c, "source", "element", "signal_id")
	f.Values.Set("factor", "1")
	d, err := s.mappingData(f, id)
	if err != nil {
		return err
	}
	return c.Render("mapping_form", d.Title, d)
}

// readMapping reads the fields that both mapping pages share. An empty bit or
// element means the whole value.
func readMapping(f *web.Form) domain.Mapping {
	m := domain.Mapping{
		Source: f.Text("source", "Source", 4096, true), Element: -1, Bit: -1,
		Unit: f.Text("unit", "Unit", 20, false), Offset: f.Float("offset", "Offset", -1e12, 1e12, false),
		Factor: f.Float("factor", "Factor", -1e12, 1e12, true), Words: f.Text("words", "Translation", 4000, false),
	}
	if f.Get("element") != "" {
		m.Element = f.Int("element", "Element", 0, 99999, true)
	}
	if f.Get("bit") != "" {
		m.Bit = f.Int("bit", "Bit", 0, 31, true)
	}
	return m
}

func (s *server) mappingCreate(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	m := readMapping(f)
	m.SignalID = f.ID("signal_id", "Signal", true)
	if f.OK() {
		err := s.svc.SaveMapping(c.Actor(), 0, id, m)
		if err == nil {
			return c.Redirect(path("/machines/%d", id), "ok", "Mapping saved. Compare the value with the machine when it has arrived.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := s.mappingData(f, id)
	if err != nil {
		return err
	}
	return c.RenderInvalid("mapping_form", d.Title, d)
}

func (s *server) mappingEditData(f *web.Form, r domain.MappingRow, m domain.Machine) (mappingForm, error) {
	d, err := s.mappingData(f, m.ID)
	d.Title, d.Action, d.Signals, d.Signal, d.Edit = "Change the mapping of "+r.Signal.Name, path("/mappings/%d/edit", r.Map.ID), nil, r.Signal, r.Map.ID
	d.Detail = []domain.Signal{r.Signal}
	return d, err
}

func (s *server) mappingEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	r, m, err := s.svc.MappingByID(id)
	if err != nil {
		return err
	}
	v := map[string]string{"source": r.Map.Source, "unit": r.Map.Unit, "factor": web.FormatFloat(r.Map.Factor), "offset": optional(r.Map.Offset), "words": r.Map.Words}
	if r.Map.Element >= 0 {
		v["element"] = whole(r.Map.Element)
	}
	if r.Map.Bit >= 0 {
		v["bit"] = whole(r.Map.Bit)
	}
	d, err := s.mappingEditData(web.NewForm(v), r, m)
	if err != nil {
		return err
	}
	return c.Render("mapping_form", d.Title, d)
}

func (s *server) mappingUpdate(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	r, m, err := s.svc.MappingByID(id)
	if err != nil {
		return err
	}
	f := c.Form()
	in := readMapping(f)
	in.SignalID = r.Map.SignalID
	if f.OK() {
		err := s.svc.SaveMapping(c.Actor(), id, m.ID, in)
		if err == nil {
			return c.Redirect(path("/machines/%d", m.ID), "ok", "Mapping saved. Compare the value with the machine again.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := s.mappingEditData(f, r, m)
	if err != nil {
		return err
	}
	return c.RenderInvalid("mapping_form", d.Title, d)
}

func (s *server) mappingDelete(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	machine, err := s.svc.DeleteMapping(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(path("/machines/%d", machine), "ok", "Mapping removed.")
}

func (s *server) mappingExport(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.MachinePage(id)
	if err != nil {
		return err
	}
	var rows [][]string
	for _, r := range v.Rows {
		if !r.Mapped() {
			continue
		}
		checked := ""
		if r.Map.Checked {
			checked = stamp(r.Map.CheckedAt)
		}
		rows = append(rows, []string{r.Signal.Name, r.Signal.Kind, r.Signal.Unit, r.Map.Source, unless(r.Map.Element), unless(r.Map.Bit), r.Map.Unit, web.FormatFloat(r.Map.Factor), web.FormatFloat(r.Map.Offset), r.Map.Words, checked, r.Map.CheckedBy})
	}
	return c.CSV(v.Code+"-mappings.csv", []string{"signal", "kind", "unit", "source", "element", "bit", "source_unit", "factor", "offset", "translation", "compared_at", "compared_by"}, rows)
}

func unless(n int64) string {
	if n < 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

type comparePage struct {
	F       *web.Form
	Row     domain.MappingRow
	Machine domain.Machine
	Units   []web.Option
	States  []web.Option
}

func (s *server) compareData(f *web.Form, id int64) (comparePage, error) {
	d := comparePage{F: f}
	var err error
	if d.Row, d.Machine, err = s.svc.MappingByID(id); err != nil {
		return d, err
	}
	for _, u := range domain.UnitNames() {
		if _, err := domain.Convert(1, u, d.Row.Signal.Unit); err == nil {
			d.Units = append(d.Units, web.Option{Value: u, Label: u})
		}
	}
	states := d.Row.Signal.States
	if d.Row.Signal.Kind == domain.Bool {
		states = []string{"true", "false"}
	}
	for _, x := range states {
		d.States = append(d.States, web.Option{Value: x, Label: x})
	}
	return d, nil
}

func (s *server) compareForm(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := web.NewForm(nil)
	d, err := s.compareData(f, id)
	if err != nil {
		return err
	}
	unit := d.Row.Map.Unit
	if unit == "" {
		unit = d.Row.Signal.Unit
	}
	f.Values.Set("unit", unit)
	f.Values.Set("tolerance", web.FormatFloat(d.Row.Signal.Deadband))
	return c.Render("compare", "Compare "+d.Row.Signal.Name, d)
}

func (s *server) compareSave(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	shown, unit := f.Text("shown", "Value on the display", 200, true), f.Text("unit", "Unit", 20, false)
	tolerance := f.Float("tolerance", "Tolerance", 0, 1e12, false)
	if f.OK() {
		k, err := s.svc.Compare(c.Actor(), id, shown, unit, tolerance)
		if err == nil {
			_, m, err := s.svc.MappingByID(id)
			if err != nil {
				return err
			}
			if k.OK {
				return c.Redirect(path("/machines/%d", m.ID), "ok", fmt.Sprintf("%s is right: display %s, hub %s.", k.Signal, k.Shown, k.Read))
			}
			return c.Redirect(path("/machines/%d", m.ID), "error", fmt.Sprintf("%s does not match: display %s, hub %s. Correct the mapping.", k.Signal, k.Shown, k.Read))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := s.compareData(f, id)
	if err != nil {
		return err
	}
	return c.RenderInvalid("compare", "Compare "+d.Row.Signal.Name, d)
}
