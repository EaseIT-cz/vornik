package cli

// GitHub #472 (GDPR design §4.23 item 4): vornikctl subject provenance
// prints the columns the design names and says what an empty answer means.

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

func TestSubjectProvenance472_BySubject(t *testing.T) {
	var b bytes.Buffer
	printSubjectProvenance(&b, "ds_1", []datasubject.Item{{Table: datasubject.TableArtifacts, RowID: "art_1",
		Source: datasubject.SourceOperatorAsserted, Origin: "a file in this deployment (upload) on 2026-11-20",
		LinkedOn: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)}})
	out := b.String()
	for _, want := range []string{"TABLE", "LINKED ON", "ORIGIN", "art_1", "2026-11-21", "(upload) on 2026-11-20"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	b.Reset()
	printSubjectProvenance(&b, "ds_1", nil)
	if !strings.Contains(b.String(), "no rows linked to ds_1") {
		t.Errorf("empty: %q", b.String())
	}
}

func TestSubjectProvenance472_ByArtifact(t *testing.T) {
	var b bytes.Buffer
	printArtifactSubjects(&b, "art_1", []subjectstore.ArtifactSubject{{SubjectID: "ds_1", DisplayName: "applicant",
		Table: datasubject.TableExtractedDocuments, RowID: "doc_1"}})
	out := b.String()
	for _, want := range []string{"SUBJECT", "NAME", "ds_1", "applicant", "extracted_documents", "doc_1", "-"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	b.Reset()
	printArtifactSubjects(&b, "art_1", nil)
	if !strings.Contains(b.String(), "no subject is linked to art_1") {
		t.Errorf("empty: %q", b.String())
	}
}

func TestSubjectProvenance472_ExactlyOneSelector(t *testing.T) {
	for _, c := range [][2]string{{"", ""}, {"ds_1", "art_1"}} {
		provenanceSubject, provenanceArtifact = c[0], c[1]
		if err := runSubjectProvenance(nil, nil); err == nil || !strings.Contains(err.Error(), "exactly one") {
			t.Errorf("%v: err %v", c, err)
		}
	}
	provenanceSubject, provenanceArtifact = "", ""
}

// GitHub #473 (GDPR design §4.24): provenance --subject also prints who
// received calls built from the subject's rows.
func TestSubjectProvenance473_PrintsTheRecipients(t *testing.T) {
	var b bytes.Buffer
	printReach(&b, datasubject.BuildReach([]datasubject.ReachCall{
		{Recipient: "bedrock:aws/eu-central-1", Via: datasubject.ViaTask, At: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), Model: "m"},
		{Recipient: "local", Via: datasubject.ViaTask, Model: "q"},
		{Recipient: "", Via: datasubject.ViaTask, Model: "old"},
	}))
	out := b.String()
	for _, want := range []string{"RECIPIENT", "bedrock:aws/eu-central-1", "task", "2026-11-20", "local calls: 1", "old", "upper bound"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
