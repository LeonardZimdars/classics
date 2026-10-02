package main

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// The pace chart, as inline SVG.
//
// Three layers, strictly separated: this file computes numbers, the template
// drops them into geometry attributes, and app.css supplies every colour. That
// split is forced by the Content-Security-Policy, which allows no inline
// styles — so a stroke colour cannot travel in a style attribute and must be a
// class instead. Geometry in `d` and `x1` is content rather than style, so it
// passes.
//
// It also rules out <img src="chart.svg">: a referenced SVG is a separate
// document that the page's stylesheet cannot reach, which would push the whole
// palette into presentation attributes and fork it from app.css.

const (
	chartW = 360.0
	chartH = 180.0

	padL = 30.0 // room for the percent labels
	padR = 8.0
	padT = 8.0
	padB = 18.0 // room for the date labels

	// A vertex every three units or so. Far more than a reading log will ever
	// contain, but it bounds the path length if somebody logs obsessively.
	maxVertices = 120
)

type Point struct{ X, Y float64 }

// Tick carries both the gridline position and where its label sits, so the
// template never does arithmetic.
type Tick struct {
	Pos     float64
	LabelAt float64
	Label   string
}

// Line is one member's pace, ready to render.
type Line struct {
	ColourClass string
	Name        string
	D           string // the polyline
	End         Point
	HasEnd      bool
	// Abandoned lines are dashed. A member who gave up should not read as
	// somebody who stalled.
	Abandoned bool
	Finished  bool
}

type Chart struct {
	W, H           float64
	X0, X1, Y0, Y1 float64
	YTicks, XTicks []Tick
	Lines          []Line

	// Both are -1 when the moment falls outside the window, which the template
	// tests before drawing — an off-canvas marker is worse than none.
	TargetX float64
	NowX    float64

	Label string // the aria-label; the chart is an img to a screen reader

	start, end time.Time
}

// NewPaceChart lays out the current round.
func NewPaceChart(book Book, series []PaceSeries, target, now time.Time, loc *time.Location) *Chart {
	c := &Chart{
		W: chartW, H: chartH,
		X0: padL, X1: chartW - padR,
		Y0: padT, Y1: chartH - padB,
		TargetX: -1,
		NowX:    -1,
		Label:   "Reading pace for " + book.Title,
	}

	c.start, c.end = windowFor(series, target, now)

	for _, pct := range []float64{0, 50, 100} {
		y := c.y(pct)
		c.YTicks = append(c.YTicks, Tick{
			Pos: y,
			// Nudged down by a third of the cap height so the text sits level
			// with its gridline rather than on top of it.
			LabelAt: y + 3,
			Label:   strconv.FormatFloat(pct, 'f', 0, 64),
		})
	}
	c.XTicks = dateTicks(c.start, c.end, loc, c.X0, c.X1)

	for _, s := range series {
		line := Line{
			ColourClass: s.ColourClass(),
			D:           c.pathFor(s),
			Abandoned:   s.State == StateAbandoned,
			Finished:    s.State == StateFinished,
		}
		if s.Member != nil {
			line.Name = s.Member.Name
		}
		if len(s.Points) > 0 {
			last := s.Points[len(s.Points)-1]
			end := Point{X: c.x(last.At), Y: c.y(last.Pct)}
			if finite(end.X) && finite(end.Y) {
				line.End, line.HasEnd = end, true
			}
		}
		// A line that produced no path is dropped rather than rendered as an
		// invisible element with a legend entry pointing at nothing.
		if line.D != "" {
			c.Lines = append(c.Lines, line)
		}
	}

	if x := c.x(target); !target.IsZero() && x >= c.X0 && x <= c.X1 {
		c.TargetX = x
	}
	if x := c.x(now); x >= c.X0 && x <= c.X1 {
		c.NowX = x
	}
	return c
}

// windowFor picks the time axis: from the first page anybody read to the later
// of now and the target, so a target that has not arrived yet is still visible
// and the chart does not rescale the moment it passes.
func windowFor(series []PaceSeries, target, now time.Time) (start, end time.Time) {
	for _, s := range series {
		for _, p := range s.Points {
			if p.At.IsZero() {
				continue
			}
			if start.IsZero() || p.At.Before(start) {
				start = p.At
			}
			if end.IsZero() || p.At.After(end) {
				end = p.At
			}
		}
	}
	if start.IsZero() {
		start = now.Add(-24 * time.Hour)
	}
	if !target.IsZero() && target.After(end) {
		end = target
	}
	if now.After(end) {
		end = now
	}
	// A window with no width divides by zero in x(). One day is the narrowest
	// thing worth drawing.
	if !end.After(start.Add(time.Hour)) {
		end = start.Add(24 * time.Hour)
	}
	return start, end
}

func (c *Chart) x(t time.Time) float64 {
	span := c.end.Sub(c.start).Seconds()
	if span <= 0 {
		return c.X0
	}
	frac := t.Sub(c.start).Seconds() / span
	return c.X0 + frac*(c.X1-c.X0)
}

func (c *Chart) y(pct float64) float64 {
	// Zero percent at the bottom, a hundred at the top.
	return c.Y1 - (pct/100)*(c.Y1-c.Y0)
}

func (c *Chart) pathFor(s PaceSeries) string {
	pts := make([]Point, 0, len(s.Points))
	for _, p := range s.Points {
		if p.At.IsZero() {
			continue
		}
		pts = append(pts, Point{X: c.x(p.At), Y: c.y(p.Pct)})
	}
	return pathD(downsample(pts, maxVertices))
}

// pathD builds an SVG path.
//
// Returns a plain string rather than template.HTMLAttr on purpose: a path
// contains none of < > & " ', so escaping it is a no-op, and marking it as
// pre-trusted would be an injection foothold bought for nothing.
//
// Non-finite points are dropped, and fewer than two survivors yields "". A
// single NaN in `d` makes the browser discard the entire path silently — no
// console error, just a chart with a missing line.
func pathD(pts []Point) string {
	var b strings.Builder
	n := 0
	for _, p := range pts {
		if !finite(p.X) || !finite(p.Y) {
			continue
		}
		if n == 0 {
			b.WriteByte('M')
		} else {
			b.WriteString(" L")
		}
		writeNum(&b, p.X)
		b.WriteByte(' ')
		writeNum(&b, p.Y)
		n++
	}
	if n < 2 {
		return ""
	}
	return b.String()
}

func writeNum(b *strings.Builder, f float64) {
	b.WriteString(strconv.FormatFloat(f, 'f', 1, 64))
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// downsample thins a long series, always keeping the first and last vertex so
// the line still starts where it started and ends where it ends.
func downsample(pts []Point, max int) []Point {
	if max < 2 || len(pts) <= max {
		return pts
	}
	out := make([]Point, 0, max)
	step := float64(len(pts)-1) / float64(max-1)
	for i := 0; i < max; i++ {
		out = append(out, pts[int(math.Round(float64(i)*step))])
	}
	return out
}

// dateTicks places at most four date labels.
//
// The first and last are pulled inward by half a label's width, because a
// centred label at the very edge of the viewBox hangs off it and gets clipped.
func dateTicks(start, end time.Time, loc *time.Location, x0, x1 float64) []Tick {
	const (
		count = 4
		inset = 16.0
	)
	span := end.Sub(start)
	if span <= 0 {
		return nil
	}

	var out []Tick
	for i := 0; i < count; i++ {
		frac := float64(i) / float64(count-1)
		pos := x0 + frac*(x1-x0)
		labelAt := pos
		if labelAt < x0+inset {
			labelAt = x0 + inset
		}
		if labelAt > x1-inset {
			labelAt = x1 - inset
		}
		at := start.Add(time.Duration(frac * float64(span)))
		out = append(out, Tick{
			Pos:     pos,
			LabelAt: labelAt,
			Label:   at.In(loc).Format("2 Jan"),
		})
	}
	return out
}

// barClass turns a percentage into one of the .w0-.w20 width classes.
//
// Its counterpart is the block at the bottom of app.css. A progress bar cannot
// carry style="width:37%" under this CSP, so the width is quantised to five
// percent steps and expressed as a class. Twenty-one classes is the whole
// vocabulary; adding a .w21 to app.css without changing this, or the reverse,
// gives silently unstyled bars.
func barClass(pct float64) string {
	if !finite(pct) || pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return "w" + strconv.Itoa(int(math.Round(pct/5)))
}
