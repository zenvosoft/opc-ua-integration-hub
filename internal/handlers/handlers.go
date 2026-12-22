// Package handlers connects the web pages and the API to the domain.
package handlers

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/domain"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/auth"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/fault"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/web"
)

type server struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	s := &server{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, s.dashboard)

	app.Page("GET /machines", auth.Viewer, s.machineList)
	app.Page("GET /machines/new", auth.Supervisor, s.machineNew)
	app.Page("POST /machines/new", auth.Supervisor, s.machineSave)
	app.Page("GET /machines/{id}", auth.Viewer, s.machineView)
	app.Page("GET /machines/{id}/edit", auth.Supervisor, s.machineEdit)
	app.Page("POST /machines/{id}/edit", auth.Supervisor, s.machineSave)
	app.Page("POST /machines/{id}/read", auth.Operator, s.machineRead)
	app.Page("POST /machines/{id}/live", auth.Supervisor, s.machineLive)
	app.Page("POST /machines/{id}/takeout", auth.Supervisor, s.machineTakeOut)
	app.Page("POST /machines/{id}/retire", auth.Supervisor, s.machineRetire)
	app.Page("POST /machines/{id}/return", auth.Supervisor, s.machineReturn)
	app.Page("POST /machines/{id}/standard", auth.Supervisor, s.machineStandard)
	app.Page("POST /machines/{id}/copy", auth.Supervisor, s.machineCopy)
	app.Page("GET /machines/{id}/connection", auth.Supervisor, s.connection)
	app.Page("GET /machines/{id}/browse", auth.Supervisor, s.browse)
	app.Page("GET /machines/{id}/mappings.csv", auth.Viewer, s.mappingExport)
	app.Page("GET /machines/{id}/mappings/new", auth.Supervisor, s.mappingNew)
	app.Page("POST /machines/{id}/mappings/new", auth.Supervisor, s.mappingCreate)
	app.Page("GET /mappings/{id}/edit", auth.Supervisor, s.mappingEdit)
	app.Page("POST /mappings/{id}/edit", auth.Supervisor, s.mappingUpdate)
	app.Page("POST /mappings/{id}/delete", auth.Supervisor, s.mappingDelete)
	app.Page("GET /mappings/{id}/compare", auth.Operator, s.compareForm)
	app.Page("POST /mappings/{id}/compare", auth.Operator, s.compareSave)

	app.Page("GET /values", auth.Viewer, s.values)
	app.Page("GET /values.csv", auth.Viewer, s.valueExport)
	app.Page("GET /history", auth.Viewer, s.history)
	app.Page("GET /history.csv", auth.Viewer, s.historyExport)

	app.Page("GET /standards", auth.Viewer, s.standardList)
	app.Page("GET /standards/new", auth.Supervisor, s.standardNew)
	app.Page("POST /standards/new", auth.Supervisor, s.standardSave)
	app.Page("GET /standards/{id}", auth.Viewer, s.standardView)
	app.Page("GET /standards/{id}/edit", auth.Supervisor, s.standardEdit)
	app.Page("POST /standards/{id}/edit", auth.Supervisor, s.standardSave)
	app.Page("POST /standards/{id}/release", auth.Supervisor, s.standardRelease)
	app.Page("POST /standards/{id}/revise", auth.Supervisor, s.standardRevise)
	app.Page("POST /standards/{id}/retire", auth.Supervisor, s.standardRetire)
	app.Page("POST /standards/{id}/delete", auth.Supervisor, s.standardDelete)
	app.Page("GET /standards/{id}/import", auth.Supervisor, s.importForm)
	app.Page("POST /standards/{id}/import", auth.Supervisor, s.importSave)
	app.Page("GET /standards/{id}/signals/new", auth.Supervisor, s.signalNew)
	app.Page("POST /standards/{id}/signals/new", auth.Supervisor, s.signalCreate)
	app.Page("GET /signals/{id}/edit", auth.Supervisor, s.signalEdit)
	app.Page("POST /signals/{id}/edit", auth.Supervisor, s.signalUpdate)
	app.Page("POST /signals/{id}/delete", auth.Supervisor, s.signalDelete)

	app.Page("GET /reports", auth.Viewer, s.reports)
	app.Page("GET /reports/states.csv", auth.Viewer, s.stateExport)
	app.Page("GET /reports/quality.csv", auth.Viewer, s.qualityExport)
	app.Page("GET /settings", auth.Supervisor, s.settingsForm)
	app.Page("POST /settings", auth.Supervisor, s.settingsSave)

	app.API("POST /api/v1/values", auth.Operator, s.apiPush)
	app.API("GET /api/v1/machines", auth.Viewer, s.apiMachines)
	app.API("GET /api/v1/history", auth.Viewer, s.apiHistory)
	app.API("GET /api/v1/standards", auth.Viewer, s.apiStandards)
}

// recordForm is the data of an add or edit page.
type recordForm struct {
	F      *web.Form
	Title  string
	Action string
	Back   string
}

// formFault turns form errors into a message for forms that have no page of
// their own.
func formFault(f *web.Form) error {
	if f.OK() {
		return nil
	}
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func path(format string, id int64) string { return fmt.Sprintf(format, id) }

func queryID(c *web.Ctx, name string) int64 {
	id, err := strconv.ParseInt(c.Query(name), 10, 64)
	if err != nil || id < 1 {
		return 0
	}
	return id
}

func exportLink(c *web.Ctx, path string) string {
	if c.R.URL.RawQuery == "" {
		return path
	}
	return path + "?" + c.R.URL.RawQuery
}

func whole(n int64) string { return strconv.FormatInt(n, 10) }

func optional(v float64) string {
	if v == 0 {
		return ""
	}
	return web.FormatFloat(v)
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func filled(c *web.Ctx, names ...string) *web.Form {
	v := map[string]string{}
	for _, n := range names {
		v[n] = c.Query(n)
	}
	return web.NewForm(v)
}

func has(text, q string) bool {
	return q == "" || strings.Contains(strings.ToLower(text), strings.ToLower(q))
}

type dashboardPage struct {
	Machines []domain.MachineRow
	Live     int
	Full     int // live machines with all values
	Setup    int
	Missing  int // mapped signals of live machines without a usable value
	Failed   int // live machines with a failed check
	Port     int64
	Clients  int
	NoStart  bool
}

func (s *server) dashboard(c *web.Ctx) error {
	board, err := s.svc.Board()
	if err != nil {
		return err
	}
	cfg, err := s.svc.Config()
	if err != nil {
		return err
	}
	d := dashboardPage{NoStart: len(board) == 0, Port: cfg.Port, Clients: s.svc.Clients()}
	for _, m := range board {
		switch m.Status {
		case domain.Setup:
			d.Setup++
		case domain.Live:
			d.Live++
			d.Missing += m.Mapped - m.Good
			if m.Good == m.Mapped {
				d.Full++
			}
			if m.Checked < m.Mapped {
				d.Failed++
			}
		default:
			continue
		}
		d.Machines = append(d.Machines, m)
	}
	return c.Render("dashboard", "Dashboard", d)
}

// valueRow is one signal of one machine on the pages that compare machines.
type valueRow struct {
	Machine domain.MachineRow
	domain.MappingRow
}

func (s *server) valueRows(c *web.Ctx) (*web.Form, []valueRow, []web.Option, error) {
	f := filled(c, "signal", "area", "q")
	board, err := s.svc.Board()
	if err != nil {
		return nil, nil, nil, err
	}
	names := map[string]bool{}
	var rows []valueRow
	for _, m := range board {
		if m.Status != domain.Live {
			continue
		}
		for _, r := range m.Rows {
			if !r.Mapped() {
				continue
			}
			names[r.Signal.Name] = true
			if (f.Get("signal") == "" || f.Get("signal") == r.Signal.Name) && has(m.Area, f.Get("area")) && has(m.Label()+" "+m.Maker(), f.Get("q")) {
				rows = append(rows, valueRow{m, r})
			}
		}
	}
	sort.SliceStable(rows, func(a, b int) bool { return rows[a].Signal.Name < rows[b].Signal.Name })
	list := make([]string, 0, len(names))
	for n := range names {
		list = append(list, n)
	}
	sort.Strings(list)
	var options []web.Option
	for _, n := range list {
		options = append(options, web.Option{Value: n, Label: n})
	}
	return f, rows, options, nil
}

type valuesPage struct {
	F       *web.Form
	Signals []web.Option
	Rows    []valueRow
	Pager   web.Pager
	Export  string
}

func (s *server) values(c *web.Ctx) error {
	f, rows, options, err := s.valueRows(c)
	if err != nil {
		return err
	}
	d := valuesPage{F: f, Signals: options, Export: exportLink(c, "/values.csv")}
	d.Rows, d.Pager = web.Paginate(c, rows, 100)
	return c.Render("values", "Values", d)
}

func (s *server) valueExport(c *web.Ctx) error {
	_, list, _, err := s.valueRows(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		value := ""
		if r.Now.Usable() {
			value = r.Now.V.Show(r.Signal)
		}
		rows = append(rows, []string{r.Signal.Name, r.Machine.Code, r.Machine.Vendor, r.Machine.Model, r.Machine.Area, value, r.Signal.Unit, quality(r.MappingRow), r.Now.Problem, stamp(r.Now.Since)})
	}
	return c.CSV("values.csv", []string{"signal", "machine", "vendor", "model", "area", "value", "unit", "quality", "problem", "since"}, rows)
}

// quality is what receivers get. A mapped signal without any reading is bad.
func quality(r domain.MappingRow) string {
	if r.Now.ID == 0 {
		return domain.Bad
	}
	return r.Now.Quality
}

var spans = []web.Option{{Value: "1", Label: "1 hour"}, {Value: "8", Label: "8 hours"}, {Value: "24", Label: "24 hours"}, {Value: "72", Label: "3 days"}, {Value: "168", Label: "7 days"}, {Value: "720", Label: "30 days"}}

type historyPage struct {
	domain.Trend
	F      *web.Form
	Hours  []web.Option
	Rows   []domain.Span // newest first
	Pager  web.Pager
	Lines  []string // SVG paths, one for each stretch with usable values
	Export string
}

func (s *server) loadTrend(c *web.Ctx) (*web.Form, domain.Trend, error) {
	f := filled(c, "machine", "signal", "hours", "until")
	hours := 8
	for _, o := range spans {
		if o.Value == f.Get("hours") {
			hours, _ = strconv.Atoi(o.Value) // the options are numbers
		}
	}
	f.Values.Set("hours", strconv.Itoa(hours))
	to := f.DateTime("until", "Until", false)
	if to.IsZero() || to.After(time.Now()) {
		to = time.Now()
	}
	v, err := s.svc.Trend(queryID(c, "machine"), f.Get("signal"), to.Add(-time.Duration(hours)*time.Hour), to)
	return f, v, err
}

func (s *server) history(c *web.Ctx) error {
	f, v, err := s.loadTrend(c)
	if err != nil {
		return err
	}
	d := historyPage{Trend: v, F: f, Hours: spans, Export: exportLink(c, "/history.csv")}
	if v.Signal.Numeric() || v.Signal.Kind == domain.Bool {
		d.Lines = curve(v)
	}
	rows := make([]domain.Span, 0, len(v.Spans))
	for i := len(v.Spans) - 1; i >= 0; i-- {
		rows = append(rows, v.Spans[i])
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 50)
	return c.Render("history", v.Machine.Code+" "+v.Signal.Name, d)
}

// curve draws steps in a box of 1000 by 200, because a value is valid until the
// next one. Times without a usable value stay empty.
func curve(v domain.Trend) []string {
	width, height := v.To.Sub(v.From).Seconds(), v.High-v.Low
	x := func(t time.Time) float64 { return t.Sub(v.From).Seconds() / width * 1000 }
	y := func(n float64) float64 {
		if height == 0 {
			return 100
		}
		return 195 - (n-v.Low)/height*190
	}
	var out []string
	var b strings.Builder
	for i, p := range v.Spans {
		if p.Quality == domain.Bad {
			continue
		}
		if b.Len() == 0 {
			fmt.Fprintf(&b, "M%.1f %.1f", x(p.From), y(p.V.N))
		} else {
			fmt.Fprintf(&b, "V%.1f", y(p.V.N))
		}
		fmt.Fprintf(&b, "H%.1f", x(p.To))
		if i+1 == len(v.Spans) || v.Spans[i+1].Quality == domain.Bad {
			out = append(out, b.String())
			b.Reset()
		}
	}
	return out
}

func (s *server) historyExport(c *web.Ctx) error {
	_, v, err := s.loadTrend(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(v.Spans))
	for _, x := range v.Spans {
		value := ""
		if x.Quality != domain.Bad {
			value = x.V.Show(v.Signal)
		}
		rows = append(rows, []string{stamp(x.From), stamp(x.To), value, v.Signal.Unit, x.Quality, x.Problem, x.Raw})
	}
	return c.CSV(strings.ToLower(v.Machine.Code+"-"+v.Signal.Name)+".csv", []string{"from", "to", "value", "unit", "quality", "problem", "vendor_value"}, rows)
}

type reportPage struct {
	F       *web.Form
	Quality []domain.Quality
	Usage   []domain.Usage
	Query   string
}

// period reads from and to, both included; the default is the last 7 days.
func period(c *web.Ctx) (f *web.Form, from, to time.Time) {
	f = filled(c, "from", "to")
	from, to = f.Date("from", "From", false), f.Date("to", "To", false)
	if to.IsZero() {
		y, m, d := time.Now().Date()
		to = time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	}
	if from.IsZero() {
		from = to.AddDate(0, 0, -6)
	}
	if to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
	}
	f.Values.Set("from", web.FormatDate(from))
	f.Values.Set("to", web.FormatDate(to))
	return f, from, to.AddDate(0, 0, 1)
}

func (s *server) reports(c *web.Ctx) error {
	f, from, to := period(c)
	d := reportPage{F: f, Query: exportLink(c, "")}
	var err error
	if d.Quality, d.Usage, err = s.svc.Report(from, to); err != nil {
		return err
	}
	return c.Render("reports", "Reports", d)
}

func (s *server) stateExport(c *web.Ctx) error {
	_, from, to := period(c)
	_, usage, err := s.svc.Report(from, to)
	if err != nil {
		return err
	}
	var rows [][]string
	for _, u := range usage {
		for _, x := range u.States {
			rows = append(rows, []string{u.Machine.Code, u.Machine.Vendor, u.Machine.Area, u.Signal, x.State, strconv.FormatFloat(x.Time.Hours(), 'f', 3, 64), strconv.FormatFloat(x.Percent, 'f', 1, 64)})
		}
	}
	return c.CSV("machine-states.csv", []string{"machine", "vendor", "area", "signal", "state", "hours", "percent"}, rows)
}

func (s *server) qualityExport(c *web.Ctx) error {
	_, from, to := period(c)
	list, _, err := s.svc.Report(from, to)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, q := range list {
		rows = append(rows, []string{q.Machine.Code, q.Machine.Vendor, q.Machine.Status, strconv.Itoa(q.Signals), strconv.FormatFloat(q.Percent(), 'f', 1, 64), strconv.Itoa(q.Gaps), q.Worst})
	}
	return c.CSV("data-quality.csv", []string{"machine", "vendor", "status", "signals", "usable_percent", "gaps", "worst_signal"}, rows)
}

func (s *server) settingsForm(c *web.Ctx) error {
	x, err := s.svc.Config()
	if err != nil {
		return err
	}
	return c.Render("settings", "Settings", web.NewForm(map[string]string{"name": x.Name, "keep_days": whole(x.KeepDays), "port": whole(x.Port)}))
}

func (s *server) settingsSave(c *web.Ctx) error {
	f := c.Form()
	name, keep := f.Text("name", "Name", 60, true), f.Int("keep_days", "Days to keep", 1, 1100, true)
	port := f.Int("port", "Port", 0, 65535, false)
	if f.OK() {
		err := s.svc.SaveConfig(c.Actor(), name, keep, port)
		if err == nil {
			return c.Redirect("/settings", "ok", "Settings saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("settings", "Settings", f)
}
