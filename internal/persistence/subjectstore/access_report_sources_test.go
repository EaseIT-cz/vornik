package subjectstore

import (
	"slices"
	"testing"

	"vornik.io/vornik/internal/datasubject"
)

// The access report tells the person which records it leaves out, from
// datasubject.PersonRowsInAccessReport; what it lists comes from personSources.
// Until #1450 nothing tied the two, so a record could be in neither the report
// nor its list of what is missing.
func TestAccessReportNamesWhatItReads_1450(t *testing.T) {
	var read []string
	for _, s := range New(nil, Dialect{Reminders: true}).personSources(datasubject.PersonScope{}) {
		read = append(read, s.table)
		if !slices.Contains(datasubject.PersonRowsInAccessReport, s.table) {
			t.Errorf("the report lists %s and also says that it does not", s.table)
		}
	}
	for _, table := range datasubject.PersonRowsInAccessReport {
		if !slices.Contains(read, table) {
			t.Errorf("the report claims to list %s, which nothing reads for it", table)
		}
	}
}
