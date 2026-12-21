// Package series is the convention that lets a gateway, another plugin and
// the agent put one plugin's daily figures beside another's: two read tools
// that every plugin with figures over time offers the same way.
//
//	metrics  lists the ids, labels and units there are
//	series   returns the points of some of them over a range
//
// Dates are the owner's local calendar dates. A day with nothing recorded
// is absent, never a zero.
package series

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/schema"
)

// Bounds on one question.
const (
	// MaxDays is the longest range.
	MaxDays = 400
	// MaxMetrics is how many metrics one call may name.
	MaxMetrics = 16
	// DefaultDays is the range when the call gives none.
	DefaultDays = 30
)

// The grains of a series.
const (
	Day  = "day"
	Week = "week"
)

// How the days of a week make its one figure.
const (
	Mean = "mean" // the mean of the days that have a figure
	Sum  = "sum"
	Last = "last" // the latest day's figure
)

// Metric describes one series a plugin offers.
type Metric struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Unit  string `json:"unit"`
	// Category is the owner's switch the agent needs open to read it, ""
	// for none.
	Category string `json:"category,omitempty"`
	// Weekly is how days make a week: Mean (the default), Sum or Last.
	Weekly string `json:"weekly,omitempty"`
}

// Point is one figure. A week's date is its Monday.
type Point struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

// Series is one metric's points, oldest first.
type Series struct {
	ID     string  `json:"id"`
	Label  string  `json:"label"`
	Unit   string  `json:"unit"`
	Points []Point `json:"points"`
}

// Withheld is a metric the owner keeps from the caller, and why.
type Withheld struct {
	ID  string `json:"id"`
	Why string `json:"why"`
}

// Result is the data of a `series` call.
type Result struct {
	From    string   `json:"from"`
	To      string   `json:"to"`
	Grain   string   `json:"grain"`
	Metrics []Series `json:"metrics"`
	// DayEnd is the clock time a plugin's day ends when that is not
	// midnight ("04:00"): what happened before it is on the day before.
	DayEnd string `json:"day_end,omitempty"`
	// Withheld are the metrics asked for that the owner keeps from this
	// caller.
	Withheld []Withheld `json:"withheld,omitempty"`
}

// Get is the series called id.
func (r *Result) Get(id string) (Series, bool) {
	for _, s := range r.Metrics {
		if s.ID == id {
			return s, true
		}
	}
	return Series{}, false
}

// Request is the arguments of a `series` call.
type Request struct {
	Metrics []string `json:"metrics"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	// Days is a range that ends at To (today when that is empty): what a
	// need, whose arguments are fixed, asks with.
	Days  int    `json:"days"`
	Grain string `json:"grain"`
}

// Source is a plugin's side of the convention.
type Source struct {
	// Metrics lists what the plugin offers now.
	Metrics func(c *plugin.Call) ([]Metric, error)
	// Points returns the daily points of m from one local date to another,
	// both included, for each day that has a figure.
	Points func(c *plugin.Call, m Metric, from, to string) ([]Point, error)
	// Today is the owner's date now, by the plugin's own day.
	Today func() (string, error)
	// DayEnd is Result.DayEnd.
	DayEnd string
	// Withhold says why the owner keeps m from this caller, "" when they
	// do not. It is asked for every metric of every call. Nil keeps
	// nothing back.
	Withhold func(c *plugin.Call, m Metric) (string, error)
}

// Tools are the plugin's `metrics` and `series` tools, both shared.
func (s Source) Tools() []plugin.Tool {
	return []plugin.Tool{
		{
			Name:        "metrics",
			Description: "The daily figures this plugin can give as a series: id, label, unit, and the category the owner must have opened for you to read it.",
			Effect:      plugin.Read, Origins: plugin.SharedReaders, Share: true, DataInMessage: true,
			Run: s.runMetrics,
		},
		{
			Name: "series",
			Description: "Figures by day or week over a range, for the metric ids `metrics` lists. A day with nothing recorded is absent, not zero. " +
				"To relate figures of two plugins, use the gateway's SeriesJoin.",
			Input: schema.Object(map[string]any{
				"metrics": schema.With(schema.Strings("Metric ids."), "minItems", 1, "maxItems", MaxMetrics),
				"from":    schema.String("First day, YYYY-MM-DD."),
				"to":      schema.String("Last day, YYYY-MM-DD. Default today."),
				"days":    schema.With(schema.Integer("Instead of from: this many days, ending at to. Default 30."), "minimum", 1, "maximum", MaxDays),
				"grain":   schema.String("Default day. A week is dated by its Monday.", Day, Week),
			}, "metrics"),
			Effect: plugin.Read, Origins: plugin.SharedReaders, Share: true, DataInMessage: true,
			Run: s.runSeries,
		},
	}
}

func (s Source) withhold(c *plugin.Call, m Metric) (string, error) {
	if s.Withhold == nil {
		return "", nil
	}
	return s.Withhold(c, m)
}

func (s Source) runMetrics(c *plugin.Call) (*plugin.Result, error) {
	if err := c.Decode(&struct{}{}); err != nil {
		return nil, err
	}
	all, err := s.Metrics(c)
	if err != nil {
		return nil, err
	}
	return plugin.OK(fmt.Sprintf("%d metrics.", len(all)), map[string]any{"metrics": all}), nil
}

func (s Source) runSeries(c *plugin.Call) (*plugin.Result, error) {
	var req Request
	if err := c.Decode(&req); err != nil {
		return nil, err
	}
	today, err := s.Today()
	if err != nil {
		return nil, err
	}
	if err := req.Resolve(today); err != nil {
		return nil, err
	}
	all, err := s.Metrics(c)
	if err != nil {
		return nil, err
	}
	known := make(map[string]Metric, len(all))
	for _, m := range all {
		known[m.ID] = m
	}
	res := &Result{From: req.From, To: req.To, Grain: req.Grain, Metrics: []Series{}, DayEnd: s.DayEnd}
	var lines []string
	for _, id := range req.Metrics {
		m, ok := known[id]
		if !ok {
			return nil, plugin.Refuse("no metric %q (metrics lists them)", id)
		}
		why, err := s.withhold(c, m)
		if err != nil {
			return nil, err
		}
		if why != "" {
			res.Withheld = append(res.Withheld, Withheld{ID: id, Why: why})
			lines = append(lines, fmt.Sprintf("%s: %s", m.Label, why))
			continue
		}
		pts, err := s.Points(c, m, req.From, req.To)
		if err != nil {
			return nil, err
		}
		if req.Grain == Week {
			pts = Weeks(pts, m.Weekly)
		}
		if pts == nil {
			pts = []Point{}
		}
		res.Metrics = append(res.Metrics, Series{ID: m.ID, Label: m.Label, Unit: m.Unit, Points: pts})
		lines = append(lines, fmt.Sprintf("%s (%s): %d %ss with a figure.", m.Label, m.Unit, len(pts), req.Grain))
	}
	return plugin.OK(fmt.Sprintf("%s to %s, by %s.\n%s", req.From, req.To, req.Grain, strings.Join(lines, "\n")), res), nil
}

// Resolve fills in the defaults and checks the request against the
// convention's bounds. An error is a plugin.Refusal.
func (r *Request) Resolve(today string) error {
	if len(r.Metrics) == 0 || len(r.Metrics) > MaxMetrics {
		return plugin.Refuse("metrics: name 1 to %d", MaxMetrics)
	}
	seen := map[string]bool{}
	for _, m := range r.Metrics {
		if seen[m] {
			return plugin.Refuse("metrics: %q is named twice", m)
		}
		seen[m] = true
	}
	switch r.Grain {
	case "":
		r.Grain = Day
	case Day, Week:
	default:
		return plugin.Refuse("grain: day or week")
	}
	if r.To == "" {
		r.To = today
	}
	to, err := time.Parse(time.DateOnly, r.To)
	if err != nil {
		return plugin.Refuse("to: use YYYY-MM-DD")
	}
	switch {
	case r.Days < 0 || r.Days > MaxDays:
		return plugin.Refuse("days: 1 to %d", MaxDays)
	case r.Days > 0 && r.From != "":
		return plugin.Refuse("give from or days, not both")
	case r.From == "":
		if r.Days == 0 {
			r.Days = DefaultDays
		}
		r.From = to.AddDate(0, 0, 1-r.Days).Format(time.DateOnly)
	}
	from, err := time.Parse(time.DateOnly, r.From)
	if err != nil {
		return plugin.Refuse("from: use YYYY-MM-DD")
	}
	if from.After(to) {
		return plugin.Refuse("from is after to")
	}
	if n := int(to.Sub(from).Hours()/24) + 1; n > MaxDays {
		return plugin.Refuse("the range is %d days; at most %d", n, MaxDays)
	}
	r.Days = 0
	return nil
}

// Weeks makes one point a week, dated by its Monday, of daily points.
func Weeks(days []Point, weekly string) []Point {
	sorted := append([]Point(nil), days...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Date < sorted[j].Date })
	var out []Point
	n := 0
	for _, p := range sorted {
		d, err := time.Parse(time.DateOnly, p.Date)
		if err != nil {
			continue
		}
		monday := d.AddDate(0, 0, -(int(d.Weekday())+6)%7).Format(time.DateOnly)
		if len(out) == 0 || out[len(out)-1].Date != monday {
			out = append(out, Point{Date: monday, Value: p.Value})
			n = 1
			continue
		}
		last := &out[len(out)-1]
		n++
		switch weekly {
		case Sum:
			last.Value += p.Value
		case Last:
			last.Value = p.Value
		default:
			last.Value += (p.Value - last.Value) / float64(n)
		}
	}
	return out
}

// Check is what is wrong with a result, for a plugin's tests.
func (r *Result) Check() error {
	from, err := time.Parse(time.DateOnly, r.From)
	if err != nil {
		return fmt.Errorf("from %q is not a date", r.From)
	}
	if r.Grain == Week {
		from = from.AddDate(0, 0, -6) // a week's Monday may be before the range
	}
	for _, s := range r.Metrics {
		if s.ID == "" || s.Label == "" {
			return fmt.Errorf("a series has no id or no label")
		}
		if s.Points == nil {
			return fmt.Errorf("%s: points is null, not a list", s.ID)
		}
		prev := ""
		for _, p := range s.Points {
			d, err := time.Parse(time.DateOnly, p.Date)
			if err != nil || d.Before(from) || p.Date > r.To {
				return fmt.Errorf("%s: %q is not a date of the range", s.ID, p.Date)
			}
			if p.Date <= prev {
				return fmt.Errorf("%s: %s is out of order or repeated", s.ID, p.Date)
			}
			if math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
				return fmt.Errorf("%s: %s is not a number", s.ID, p.Date)
			}
			prev = p.Date
		}
	}
	return nil
}
