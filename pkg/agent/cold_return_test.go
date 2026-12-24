package agent

import (
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestColdReturnMinimum(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after int
		full, reduced float64
		want          bool
	}{
		{"quarter and quarter dollar", 125000, 93750, 1, .75, true},
		{"large absolute but too little relative", 400000, 310000, 3.2, 2.48, false},
		{"large relative but pennies", 30000, 10000, .24, .08, false},
		{"large session below half", 400000, 220000, 3.2, 1.76, true},
		{"unknown rate", 120000, 90000, 0, 0, true},
		{"unknown small", 50000, 25000, 0, 0, false},
		{"unknown modest", 400000, 320000, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if worthDropping(core.ColdReturn{BeforeUSD: tc.full, AfterUSD: tc.reduced}, tc.before, tc.after) != tc.want {
				t.Fatal("wrong eligibility")
			}
		})
	}
}
