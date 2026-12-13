package stats

import (
	"reflect"
	"testing"
)

func pts(ts ...int64) []Point {
	out := make([]Point, 0, len(ts))
	for _, t := range ts {
		out = append(out, Point{T: t, N: 1})
	}
	return out
}

func starts(p []Point) []int64 {
	out := []int64{}
	for _, x := range p {
		out = append(out, x.T)
	}
	return out
}

func TestPlace(t *testing.T) {
	cases := []struct {
		name           string
		in             []Point
		u              int64
		wantT          int64
		same, ok       bool
		wantStartsLeft []int64
	}{
		{"empty", nil, 305, 300, false, true, []int64{}},
		{"same bucket", pts(300), 599, 300, true, true, []int64{300}},
		{"next bucket", pts(300), 600, 600, false, true, []int64{300}},
		{"small jitter ignored", pts(900), 650, 600, false, false, []int64{900}},
		{"clock rewind drops future", pts(300, 600, 1800, 2100), 700, 600, false, true, []int64{300}},
	}
	for _, c := range cases {
		out, tt, same, ok := place(c.in, c.u, 300)
		if tt != c.wantT || same != c.same || ok != c.ok || !reflect.DeepEqual(starts(out), c.wantStartsLeft) {
			t.Errorf("%s: t=%d same=%v ok=%v starts=%v", c.name, tt, same, ok, starts(out))
		}
	}
}

func TestPrune(t *testing.T) {
	if got := starts(prune(pts(0, 300, 600), 300)); !reflect.DeepEqual(got, []int64{600}) {
		t.Fatalf("%v", got)
	}
}

func TestClean(t *testing.T) {
	in := []Point{{T: 0, N: 1}, {T: 301, N: 1}, {T: 300, N: 0}, {T: 600, N: 1}, {T: 600, N: 1}, {T: 900, N: 1}}
	got := starts(clean(in, 300, 600, func(p Point) bool { return p.N == 0 }))
	// 301 misaligned, 300 empty, second 600 duplicate, 0 is at/before 900-600=300
	if !reflect.DeepEqual(got, []int64{600, 900}) {
		t.Fatalf("%v", got)
	}
	many := pts(300, 600, 900, 1200)
	if got := starts(clean(many, 300, 1e9, func(Point) bool { return false })); len(got) != 4 {
		t.Fatalf("%v", got)
	}
	if got := starts(clean(pts(300, 600, 900), 300, 600, func(Point) bool { return false })); !reflect.DeepEqual(got, []int64{600, 900}) {
		t.Fatalf("cap: %v", got)
	}
}
