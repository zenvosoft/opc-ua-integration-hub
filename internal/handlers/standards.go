package handlers

import (
	"fmt"
	"strings"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/domain"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/fault"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/web"
)

func (s *server) standardList(c *web.Ctx) error {
	list, err := s.svc.Standards()
	if err != nil {
		return err
	}
	return c.Render("standards", "Standards", list)
}

func (s *server) standardView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.StandardByID(id)
	if err != nil {
		return err
	}
	return c.Render("standard", v.Label(), v)
}

type standardForm struct {
	recordForm
	New bool
}

func standardData(f *web.Form, id int64) standardForm {
	if id == 0 {
		return standardForm{recordForm{f, "Add standard", "/standards/new", "/standards"}, true}
	}
	return standardForm{recordForm{f, "Rename standard", path("/standards/%d/edit", id), path("/standards/%d", id)}, false}
}

func (s *server) standardNew(c *web.Ctx) error {
	d := standardData(web.NewForm(nil), 0)
	return c.Render("standard_form", d.Title, d)
}

func (s *server) standardEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.StandardByID(id)
	if err != nil {
		return err
	}
	d := standardData(web.NewForm(map[string]string{"name": v.Name}), id)
	return c.Render("standard_form", d.Title, d)
}

func (s *server) standardSave(c *web.Ctx) error {
	var id int64
	if c.R.PathValue("id") != "" {
		var err error
		if id, err = c.PathID(); err != nil {
			return err
		}
	}
	f := c.Form()
	name, code := f.Text("name", "Name", 100, true), ""
	if id == 0 {
		code = f.Text("code", "Code", 30, true)
	}
	if f.OK() {
		saved, err := s.svc.SaveStandard(c.Actor(), id, code, name)
		if err == nil {
			return c.Redirect(path("/standards/%d", saved), "ok", "Standard saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d := standardData(f, id)
	return c.RenderInvalid("standard_form", d.Title, d)
}

func (s *server) standardRelease(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := s.svc.Release(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect(path("/standards/%d", id), "ok", "The standard is released. Machines can use it now.")
}

func (s *server) standardRevise(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	next, err := s.svc.Revise(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(path("/standards/%d", next), "ok", "This is the draft of the new revision. Machines stay on the old one until you move them.")
}

func (s *server) standardRetire(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := s.svc.RetireStandard(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect(path("/standards/%d", id), "ok", "The standard is retired.")
}

func (s *server) standardDelete(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := s.svc.DeleteDraft(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect("/standards", "ok", "Draft deleted.")
}

func (s *server) importForm(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.StandardByID(id)
	if err != nil {
		return err
	}
	return c.Render("signal_import", "Import signals", recordForm{web.NewForm(nil), "Import signals into " + v.Label(), path("/standards/%d/import", id), path("/standards/%d", id)})
}

func (s *server) importSave(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	list := f.Text("list", "List", 200_000, true)
	if f.OK() {
		n, err := s.svc.ImportSignals(c.Actor(), id, list)
		if err == nil {
			return c.Redirect(path("/standards/%d", id), "ok", fmt.Sprintf("%d signals imported.", n))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("signal_import", "Import signals", recordForm{f, "Import signals", path("/standards/%d/import", id), path("/standards/%d", id)})
}

var signalKinds = []web.Option{
	{Value: domain.State, Label: "State, one of a list of words"}, {Value: domain.Number, Label: "Number"}, {Value: domain.Whole, Label: "Whole number"},
	{Value: domain.Bool, Label: "Yes or no"}, {Value: domain.Text, Label: "Text"},
}

type signalForm struct {
	recordForm
	Kinds []web.Option
	Units []string
}

func signalData(f *web.Form, id, standard int64) signalForm {
	d := signalForm{recordForm{f, "Add signal", path("/standards/%d/signals/new", standard), path("/standards/%d", standard)}, signalKinds, domain.UnitNames()}
	if id != 0 {
		d.Title, d.Action = "Edit signal", path("/signals/%d/edit", id)
	}
	return d
}

func (s *server) signalNew(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if _, err := s.svc.StandardByID(id); err != nil {
		return err
	}
	d := signalData(web.NewForm(nil), 0, id)
	return c.Render("signal_form", d.Title, d)
}

func readSignal(f *web.Form) domain.Signal {
	return domain.Signal{
		Name: f.Text("name", "Name", 40, true), Description: f.Text("description", "Description", 200, false), Kind: f.Choice("kind", "Kind", signalKinds, true),
		Unit: f.Text("unit", "Unit", 20, false), States: domain.Words(f.Text("states", "States", 1000, false)), Required: f.Bool("required"),
		Low: f.Float("low", "Lowest plausible value", -1e15, 1e15, false), High: f.Float("high", "Highest plausible value", -1e15, 1e15, false),
		Deadband: f.Float("deadband", "Deadband", 0, 1e12, false),
	}
}

func (s *server) signalCreate(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	return s.signalSave(c, 0, id)
}

func (s *server) signalUpdate(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	g, _, err := s.svc.SignalByID(id)
	if err != nil {
		return err
	}
	return s.signalSave(c, id, g.StandardID)
}

func (s *server) signalSave(c *web.Ctx, id, standard int64) error {
	f := c.Form()
	g := readSignal(f)
	if f.OK() {
		err := s.svc.SaveSignal(c.Actor(), id, standard, g)
		if err == nil {
			return c.Redirect(path("/standards/%d", standard), "ok", "Signal saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d := signalData(f, id, standard)
	return c.RenderInvalid("signal_form", d.Title, d)
}

func (s *server) signalEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	g, x, err := s.svc.SignalByID(id)
	if err != nil {
		return err
	}
	v := map[string]string{"name": g.Name, "description": g.Description, "kind": g.Kind, "unit": g.Unit, "states": strings.Join(g.States, ", "), "required": web.Checked(g.Required), "deadband": optional(g.Deadband)}
	if g.High > g.Low {
		v["low"], v["high"] = web.FormatFloat(g.Low), web.FormatFloat(g.High)
	}
	d := signalData(web.NewForm(v), id, x.ID)
	return c.Render("signal_form", d.Title, d)
}

func (s *server) signalDelete(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	standard, err := s.svc.DeleteSignal(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(path("/standards/%d", standard), "ok", "Signal removed.")
}

type pushed struct {
	Machine string         `json:"machine"`
	At      time.Time      `json:"at"`
	Values  map[string]any `json:"values"`
}

// apiPush takes values under the names of the vendor.
func (s *server) apiPush(c *web.Ctx) error {
	var in pushed
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	out, err := s.svc.Push(in.Machine, in.At, in.Values)
	if err != nil {
		return err
	}
	return c.JSON(200, out)
}

func jsonValue(g domain.Signal, v domain.Value) any {
	switch g.Kind {
	case domain.Bool:
		return v.N != 0
	case domain.Text, domain.State:
		return v.T
	}
	return v.N
}

// apiMachines returns live machines in the standard form. machine and standard
// limit the answer; all=true adds machines that are being set up.
func (s *server) apiMachines(c *web.Ctx) error {
	board, err := s.svc.Board()
	if err != nil {
		return err
	}
	out := []map[string]any{}
	for _, m := range board {
		if m.Status != domain.Live && (c.Query("all") != "true" || m.Status == domain.Closed) {
			continue
		}
		if q := c.Query("machine"); q != "" && !strings.EqualFold(q, m.Code) {
			continue
		}
		if q := c.Query("standard"); q != "" && !strings.EqualFold(q, m.Standard.Code) {
			continue
		}
		signals := map[string]any{}
		for _, r := range m.Rows {
			if !r.Mapped() {
				continue
			}
			v := map[string]any{"value": nil, "quality": quality(r), "since": stamp(r.Now.Since)}
			if r.Now.Usable() {
				v["value"] = jsonValue(r.Signal, r.Now.V)
			}
			if r.Signal.Unit != "" {
				v["unit"] = r.Signal.Unit
			}
			if r.Now.Problem != "" {
				v["problem"] = r.Now.Problem
			}
			signals[r.Signal.Name] = v
		}
		out = append(out, map[string]any{
			"machine": m.Code, "name": m.Name, "vendor": m.Vendor, "model": m.Model, "area": m.Area, "status": m.Status,
			"standard": m.Standard.Code, "revision": m.Standard.Revision, "last_contact": stamp(m.Link.Contact), "signals": signals,
		})
	}
	return c.JSON(200, map[string]any{"machines": out})
}

// apiHistory returns the readings of one signal: machine, signal, from and to.
func (s *server) apiHistory(c *web.Ctx) error {
	from, err1 := time.Parse(time.RFC3339, c.Query("from"))
	to, err2 := time.Parse(time.RFC3339, c.Query("to"))
	if err1 != nil || err2 != nil || !to.After(from) {
		return fault.Invalid("", "Send from and to as RFC 3339 times, such as 2026-12-22T06:00:00Z, with to after from.")
	}
	board, err := s.svc.Board()
	if err != nil {
		return err
	}
	for _, m := range board {
		if !strings.EqualFold(m.Code, c.Query("machine")) {
			continue
		}
		v, err := s.svc.Trend(m.ID, c.Query("signal"), from, to)
		if err != nil {
			return err
		}
		points := make([]map[string]any, 0, len(v.Spans))
		for _, x := range v.Spans {
			p := map[string]any{"from": stamp(x.From), "to": stamp(x.To), "quality": x.Quality, "value": nil}
			if x.Quality != domain.Bad {
				p["value"] = jsonValue(v.Signal, x.V)
			}
			points = append(points, p)
		}
		out := map[string]any{"machine": m.Code, "signal": v.Signal.Name, "unit": v.Signal.Unit, "readings": points}
		if v.Signal.Numeric() && v.Usable > 0 {
			out["average"], out["low"], out["high"] = v.Average, v.Low, v.High
		}
		return c.JSON(200, out)
	}
	return c.JSON(404, map[string]string{"error": "There is no such machine."})
}

// apiStandards describes the released standards to programs that read values.
func (s *server) apiStandards(c *web.Ctx) error {
	list, err := s.svc.Standards()
	if err != nil {
		return err
	}
	out := []map[string]any{}
	for _, x := range list {
		if x.Status != domain.Released {
			continue
		}
		v, err := s.svc.StandardByID(x.ID)
		if err != nil {
			return err
		}
		signals := []map[string]any{}
		for _, g := range v.Signals {
			e := map[string]any{"name": g.Name, "kind": g.Kind, "required": g.Required, "description": g.Description}
			if g.Unit != "" {
				e["unit"] = g.Unit
			}
			if g.Kind == domain.State {
				e["states"] = g.States
			}
			signals = append(signals, e)
		}
		out = append(out, map[string]any{"standard": x.Code, "revision": x.Revision, "name": x.Name, "signals": signals})
	}
	return c.JSON(200, map[string]any{"standards": out})
}
