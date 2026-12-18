package protoutil

import (
	"reflect"
	"testing"
	"time"

	"github.com/hashicorp/cronexpr"
)

func TestParseCronOversizedStep(t *testing.T) {
	ref := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cases := map[string]string{
		"30 1/24 * * *":    "30 1 * * *",
		"15 4/24 * * *":    "15 4 * * *",
		"*/60 */24 * * *":  "0 0 * * *",
		"0 2-5/30 * * *":   "0 2 * * *",
		"0 3,4/24 * * *":   "0 3,4 * * *",
		"0 0 1/40 * *":     "0 0 1 * *",
		"0 0 4/24 1 * * *": "0 0 4 1 * * *",
		"0 0/12 * * *":     "0 0/12 * * *",
	}
	for expr, want := range cases {
		got, err := parseCron(expr)
		if err != nil {
			t.Errorf("parseCron(%q) error: %v", expr, err)
			continue
		}
		wantExpr := cronexpr.MustParse(want)
		if g, w := got.NextN(ref, 5), wantExpr.NextN(ref, 5); !reflect.DeepEqual(g, w) {
			t.Errorf("parseCron(%q).NextN = %v, want %v (same as %q)", expr, g, w, want)
		}
	}
}
