package fixture

import "testing"

func TestAverage(t *testing.T) {
	cases := []struct {
		in   []float64
		want float64
	}{
		{nil, 0},
		{[]float64{4}, 4},
		{[]float64{1, 2, 3}, 2},
		{[]float64{2.5, 3.5}, 3},
	}
	for _, c := range cases {
		if got := Average(c.in); got != c.want {
			t.Errorf("Average(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}
