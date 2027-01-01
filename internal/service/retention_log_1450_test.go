package service

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/retention"
)

// GitHub #1450: a sweep that deleted only call tickets, sessions, keys or records
// of who allowed a chat memory logged nothing. Every count of the sweeper is set
// alone here, and some line must carry it.
func TestSweepCountsAreAllLogged_1450(t *testing.T) {
	c := &Container{}
	dumps := retention.UpgradeDumpPolicy{Root: filepath.Join(t.TempDir(), "none")}
	examined := 0
	each := func(counts reflect.Value, skip map[string]bool, log func(l zerolog.Logger)) {
		for i := range counts.NumField() {
			f, name := counts.Field(i), counts.Type().Field(i).Name
			switch {
			case skip[name]:
				continue
			case f.Kind() == reflect.Int:
				f.SetInt(7431)
			case f.Kind() == reflect.Map:
				f.Set(reflect.ValueOf(map[string]int{"execution_live_events": 7431}))
			default:
				t.Fatalf("%s.%s is a %s: say here how it is logged", counts.Type(), name, f.Kind())
			}
			examined++
			var out bytes.Buffer
			log(zerolog.New(&out))
			if !carries(t, out.Bytes(), 7431) {
				t.Errorf("no log line carries %s.%s: %s", counts.Type(), name, out.String())
			}
			f.SetZero()
		}
	}
	var g retention.GlobalCounts
	each(reflect.ValueOf(&g).Elem(), nil, func(l zerolog.Logger) {
		c.Logger = l
		logSwept(c.Logger.Info(), "global", globalRows(g))
		logRestricted(c.Logger.Info(), restrictedGlobal(g))
		c.logDerivedCopySweep(g, dumps)
	})
	var p retention.Counts
	// ArtifactFilesUncounted is set by a preview, which logs nothing.
	each(reflect.ValueOf(&p).Elem(), map[string]bool{"ArtifactFilesUncounted": true}, func(l zerolog.Logger) {
		logSwept(l.Info(), "project", projectRows(p))
		logRestricted(l.Info(), p.Restricted)
	})
	t.Logf("%d counts examined", examined)

	// With the sweeper off only these run, so their own line must name them.
	var out bytes.Buffer
	l := zerolog.New(&out)
	logSwept(l.Info(), "housekeeping", housekeepingRows(retention.GlobalCounts{CallTickets: 7431}))
	if !carries(t, out.Bytes(), 7431) {
		t.Errorf("the housekeeping line does not name the call tickets: %s", out.String())
	}
}

func carries(t *testing.T, lines []byte, want float64) bool {
	t.Helper()
	for line := range bytes.Lines(lines) {
		var fields map[string]any
		if err := json.Unmarshal(line, &fields); err != nil {
			t.Fatal(err)
		}
		for _, v := range fields {
			if v == want {
				return true
			}
		}
	}
	return false
}
