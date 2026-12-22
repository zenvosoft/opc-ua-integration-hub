package domain

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/opc-ua-integration-hub/internal/opcua"
)

// unit converts to the base unit of its dimension: base = value × factor + shift.
type unit struct {
	name, dimension string
	factor, shift   float64
}

// units lists the units that the hub can convert. The factors are the exact
// definitions where they exist (inch, pound, pound-force), otherwise rounded to
// at least nine digits. Other units can be used too, but not converted.
var units = []unit{
	{"°C", "temperature", 1, 0},
	{"°F", "temperature", 5.0 / 9, -160.0 / 9},
	{"K", "temperature", 1, -273.15},
	{"bar", "pressure", 1, 0},
	{"mbar", "pressure", 0.001, 0},
	{"kPa", "pressure", 0.01, 0},
	{"MPa", "pressure", 10, 0},
	{"psi", "pressure", 0.0689475729317, 0},
	{"mm", "length", 1, 0},
	{"µm", "length", 0.001, 0},
	{"cm", "length", 10, 0},
	{"m", "length", 1000, 0},
	{"in", "length", 25.4, 0},
	{"mm/min", "speed", 1, 0},
	{"mm/s", "speed", 60, 0},
	{"m/min", "speed", 1000, 0},
	{"m/s", "speed", 60000, 0},
	{"in/min", "speed", 25.4, 0},
	{"1/min", "rotation", 1, 0},
	{"rpm", "rotation", 1, 0},
	{"1/s", "rotation", 60, 0},
	{"kW", "power", 1, 0},
	{"W", "power", 0.001, 0},
	{"hp", "power", 0.745699871582, 0},
	{"kWh", "energy", 1, 0},
	{"Wh", "energy", 0.001, 0},
	{"MWh", "energy", 1000, 0},
	{"MJ", "energy", 1 / 3.6, 0},
	{"l/min", "flow", 1, 0},
	{"l/h", "flow", 1.0 / 60, 0},
	{"m³/h", "flow", 1000.0 / 60, 0},
	{"gal/min", "flow", 3.785411784, 0},
	{"kN", "force", 1, 0},
	{"N", "force", 0.001, 0},
	{"lbf", "force", 0.0044482216152605, 0},
	{"Nm", "torque", 1, 0},
	{"lbf·ft", "torque", 1.3558179483314, 0},
	{"lbf·in", "torque", 0.112984829027617, 0},
	{"kg", "mass", 1, 0},
	{"g", "mass", 0.001, 0},
	{"t", "mass", 1000, 0},
	{"lb", "mass", 0.45359237, 0},
	{"s", "time", 1, 0},
	{"ms", "time", 0.001, 0},
	{"min", "time", 60, 0},
	{"h", "time", 3600, 0},
	{"A", "current", 1, 0},
	{"mA", "current", 0.001, 0},
	{"V", "voltage", 1, 0},
	{"mV", "voltage", 0.001, 0},
	{"%", "share", 1, 0},
	{"ratio 0-1", "share", 100, 0},
	{"pcs", "count", 1, 0},
}

func unitOf(name string) (unit, bool) {
	for _, u := range units {
		if u.name == name {
			return u, true
		}
	}
	return unit{}, false
}

// UnitNames lists the units that can be converted.
func UnitNames() []string {
	out := make([]string, 0, len(units))
	for _, u := range units {
		out = append(out, u.name)
	}
	return out
}

// convertible tells whether values can go from one unit to another.
func convertible(from, to string) bool {
	a, ok1 := unitOf(from)
	b, ok2 := unitOf(to)
	return from == to || ok1 && ok2 && a.dimension == b.dimension
}

// Convert changes the unit of a number.
func Convert(v float64, from, to string) (float64, error) {
	if from == to || from == "" {
		return v, nil
	}
	if !convertible(from, to) {
		return 0, fmt.Errorf("%s cannot be converted to %s", from, to)
	}
	a, _ := unitOf(from)
	b, _ := unitOf(to)
	return tidy((v*a.factor + a.shift - b.shift) / b.factor), nil
}

// tidy removes the noise of binary arithmetic after the 12th digit. Whole
// numbers have none, and large counters need all their digits.
func tidy(v float64) float64 {
	if v == math.Trunc(v) {
		return v
	}
	r, err := strconv.ParseFloat(strconv.FormatFloat(v, 'g', 12, 64), 64)
	if err != nil {
		return v
	}
	return r
}

// parseWords reads "3=RUNNING" lines. Both sides are trimmed. A single line may
// hold several pairs, separated by commas.
func parseWords(text string) (map[string]string, error) {
	out := map[string]string{}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if parts := strings.Split(lines[0], ","); len(lines) == 1 && !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(p, "=") }) {
		lines = parts
	}
	for _, l := range lines {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		i := strings.LastIndex(l, "=")
		if i < 1 || i == len(l)-1 {
			return nil, fmt.Errorf("write each line as VENDOR VALUE=STANDARD VALUE, not %q", l)
		}
		k, v := strings.ToLower(strings.TrimSpace(l[:i])), strings.TrimSpace(l[i+1:])
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("%q is translated twice", k)
		}
		out[k] = v
	}
	return out, nil
}

// raw is a value as the machine sends it, in the forms that conversions need.
type raw struct {
	text   string
	n      float64
	number bool
}

func rawOf(v any) (raw, error) {
	switch v := v.(type) {
	case nil:
		return raw{}, errors.New("the machine sends an empty value")
	case bool:
		if v {
			return raw{text: "true", n: 1, number: true}, nil
		}
		return raw{text: "false", number: true}, nil
	case int64:
		return raw{text: strconv.FormatInt(v, 10), n: float64(v), number: true}, nil
	case uint64:
		return raw{text: strconv.FormatUint(v, 10), n: float64(v), number: true}, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return raw{}, errors.New("the machine sends \"not a number\"")
		}
		return raw{text: number(v), n: v, number: true}, nil
	case string:
		return textRaw(v), nil
	case opcua.Text:
		return textRaw(string(v)), nil
	case time.Time:
		return textRaw(v.Format(time.RFC3339)), nil
	case opcua.NodeID, opcua.Name:
		return textRaw(opcua.Show(v)), nil
	case []any:
		return raw{}, errors.New("this is a list: choose the element")
	}
	return raw{}, errors.New("structures are not supported: choose a single value inside")
}

func textRaw(s string) raw {
	r := raw{text: strings.TrimSpace(s)}
	// Some controllers send numbers as text.
	if n, err := strconv.ParseFloat(r.text, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
		r.n, r.number = n, true
	}
	return r
}

// Input is what arrived for one mapping.
type Input struct {
	Value   any
	Quality string // Good, Uncertain or Bad
	Problem string
}

// Result is the converted value of one mapping.
type Result struct {
	V       Value
	Quality string
	Problem string
	Raw     string
}

// Apply converts what the machine sent into the standard form.
func (m Mapping) Apply(s Signal, in Input) Result {
	out := Result{Quality: in.Quality, Problem: in.Problem}
	if in.Quality == Bad {
		return out
	}
	fail := func(format string, args ...any) Result {
		out.V, out.Quality, out.Problem = Value{}, Bad, fmt.Sprintf(format, args...)
		return out
	}
	v := in.Value
	if m.Element >= 0 {
		list, ok := v.([]any)
		if !ok || int(m.Element) >= len(list) {
			return fail("there is no element %d", m.Element)
		}
		v = list[m.Element]
	}
	r, err := rawOf(v)
	if err != nil {
		return fail("%v", err)
	}
	out.Raw = short(r.text)
	if m.Bit >= 0 {
		if !r.number || r.n != math.Trunc(r.n) || math.Abs(r.n) >= 1<<53 {
			return fail("bit %d of %q does not exist", m.Bit, out.Raw)
		}
		r.n = float64(int64(r.n) >> uint(m.Bit) & 1)
		r.text = number(r.n)
		out.Raw += ", bit " + strconv.FormatInt(m.Bit, 10) + " = " + r.text
	}
	if m.Words != "" {
		words, err := parseWords(m.Words)
		if err != nil {
			return fail("%v", err)
		}
		word, ok := words[strings.ToLower(r.text)]
		if !ok {
			word, ok = words["*"]
		}
		if !ok {
			return fail("%q has no translation", out.Raw)
		}
		r = textRaw(word)
	}
	switch s.Kind {
	case Text:
		out.V.T = r.text
	case State:
		for _, x := range s.States {
			if strings.EqualFold(x, r.text) {
				out.V.T = x
				return out
			}
		}
		return fail("%q is not one of the standard states", short(r.text))
	case Bool:
		switch {
		case strings.EqualFold(r.text, "true"):
			out.V.N = 1
		case strings.EqualFold(r.text, "false"):
		case r.number && r.n != 0:
			out.V.N = 1
		case !r.number:
			return fail("%q is neither true nor false", out.Raw)
		}
	default:
		if !r.number {
			return fail("%q is not a number", out.Raw)
		}
		n, err := Convert(tidy(r.n*m.Factor+m.Offset), m.Unit, s.Unit)
		if err != nil {
			return fail("%v", err)
		}
		if s.Kind == Whole {
			n = math.Round(n)
		}
		if math.IsInf(n, 0) || math.IsNaN(n) || s.High > s.Low && (n < s.Low || n > s.High) {
			return fail("%s is outside the plausible range %s to %s", strings.TrimSpace(number(n)+" "+s.Unit), number(s.Low), number(s.High))
		}
		out.V.N = n
	}
	return out
}

func short(s string) string {
	if r := []rune(s); len(r) > 80 {
		return string(r[:80]) + "..."
	}
	return s
}
