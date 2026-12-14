package ui

import (
	"fmt"
	"math"
	"strings"
)

// fmtMoney renders a dollar amount with thousands separators and two
// decimals: $1,063,203.12, -$17.44, $0.00 (trading dashboard design,
// amendment 2026-12-06).
func fmtMoney(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "—"
	}
	sign := ""
	if v < 0 {
		v = -v
		if math.Round(v*100) != 0 { // -$0.004 is $0.00, not -$0.00 (review 88fc F3)
			sign = "-"
		}
	}
	cents := int64(math.Round(v * 100))
	whole, frac := cents/100, cents%100
	digits := fmt.Sprintf("%d", whole)
	var b strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	return fmt.Sprintf("%s$%s.%02d", sign, b.String(), frac)
}

// judgeMin is the sample under which the dashboard shows a ratio as "—"
// with its count: 20 closed trades for win rate and profit factor, 20
// sessions for the soak Sharpe (amendment 2026-12-06).
const judgeMin = 20
