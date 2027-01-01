package agentbench

// GitHub #1310: the pg-go-baffling-birthdays reference used 8,192 rounds,
// so the ±2-point suite tolerance was only ~3.6 standard errors at p=0.5
// and a correct reference missed by chance. Found at: integration (full
// go test ./... run, 2026-12-24). This deterministic test reads the
// reference source and asserts its round count gives at least 6 standard
// errors of margin; it does not run the reference or draw samples.

import (
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestBafflingBirthdaysReferenceRounds1310(t *testing.T) {
	data, err := os.ReadFile("tasksets/testdata/polyglot/go/baffling-birthdays/reference/baffling_birthdays.go")
	if err != nil {
		t.Fatalf("read reference: %v", err)
	}
	m := regexp.MustCompile(`rounds\s*:=\s*(\d+)\s*\*\s*(\d+)`).FindSubmatch(data)
	if m == nil {
		t.Fatalf("reference does not set rounds as a product of two integers:\n%s", data)
	}
	a, err1 := strconv.Atoi(string(m[1]))
	b, err2 := strconv.Atoi(string(m[2]))
	if err1 != nil || err2 != nil {
		t.Fatalf("parse rounds factors: %v / %v", err1, err2)
	}
	rounds := a * b
	// Standard error of a percentage at p=0.5 is sqrt(50*50/rounds) points;
	// the ±2 tolerance must be at least 6 standard errors.
	if se := math.Sqrt(2500.0 / float64(rounds)); se > 2.0/6.0 {
		t.Fatalf("rounds=%d gives SE %.4f points at p=0.5, want <= %.4f (tolerance / 6)", rounds, se, 2.0/6.0)
	}
	if rounds < 22500 {
		t.Fatalf("rounds=%d, want >= 22500", rounds)
	}
	if !strings.Contains(string(data), "func EstimatedProbability(size int) float64") {
		t.Fatalf("reference EstimatedProbability signature changed")
	}
}
