package api

import (
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/projectdeps"
)

func TestProjectDependenciesUnwiredReportsSkippedNotOK(t *testing.T) {
	// 2026-08-26-doctor-skipped-vs-ok-design: a check that cannot
	// distinguish "examined and clean" from "never examined" reports the
	// first and means the second.
	got := (&DoctorHandlers{}).checkProjectDependencies()

	if got.Status != "SKIPPED" {
		t.Fatalf("Status = %q, want SKIPPED", got.Status)
	}
	if !strings.Contains(got.Message, "NOT a statement") {
		t.Fatalf("Message = %q, want it to disclaim what it did not check", got.Message)
	}
}

func inventory(items ...ProjectDependencyStatus) DependencyInventory {
	return func() []ProjectDependencyStatus { return items }
}

func TestProjectDependenciesWithNoManifestsIsOK(t *testing.T) {
	h := &DoctorHandlers{}
	h.SetDependencyInventory(inventory())

	got := h.checkProjectDependencies()
	if got.Status != "OK" {
		t.Fatalf("Status = %q, want OK: no manifest is the documented default", got.Status)
	}
}

func TestProjectDependenciesAllMaterialisedIsOK(t *testing.T) {
	h := &DoctorHandlers{}
	h.SetDependencyInventory(inventory(ProjectDependencyStatus{
		ProjectID: "headmatch",
		Plans: []projectdeps.Plan{
			{Entry: projectdeps.Entry{Ecosystem: projectdeps.EcosystemPip}, Key: "pip-linux-amd64-abc", Materialised: true},
		},
	}))

	got := h.checkProjectDependencies()
	if got.Status != "OK" {
		t.Fatalf("Status = %q (%s), want OK", got.Status, got.Message)
	}
	if !strings.Contains(got.Message, "1 declared dependency sets") {
		t.Fatalf("Message = %q, want the count it examined", got.Message)
	}
}

func TestProjectDependenciesPendingWarnsAndNamesTheRemedy(t *testing.T) {
	// Not a defect — a fresh install, a changed lockfile, or an
	// air-gapped deployment awaiting an import. It IS a statement that
	// the reviewer case does not work right now.
	h := &DoctorHandlers{}
	h.SetDependencyInventory(inventory(ProjectDependencyStatus{
		ProjectID: "headmatch",
		Plans: []projectdeps.Plan{
			{Entry: projectdeps.Entry{Ecosystem: projectdeps.EcosystemPip}, Key: "pip-linux-amd64-abc"},
		},
	}))

	got := h.checkProjectDependencies()
	if got.Status != "WARNING" {
		t.Fatalf("Status = %q, want WARNING", got.Status)
	}
	for _, want := range []string{"headmatch", "pip-linux-amd64-abc", "vornikctl deps install headmatch"} {
		if !strings.Contains(got.Message, want) {
			t.Fatalf("Message = %q, want it to carry %q", got.Message, want)
		}
	}
}

func TestProjectDependenciesBrokenManifestIsAnError(t *testing.T) {
	h := &DoctorHandlers{}
	h.SetDependencyInventory(inventory(
		ProjectDependencyStatus{
			ProjectID: "headmatch",
			Plans: []projectdeps.Plan{
				{Entry: projectdeps.Entry{Ecosystem: projectdeps.EcosystemPip}, Problem: errors.New("requirements.lock:4: carries no --hash=")},
			},
		},
		ProjectDependencyStatus{
			ProjectID: "othersvc",
			Plans: []projectdeps.Plan{
				{Entry: projectdeps.Entry{Ecosystem: projectdeps.EcosystemPip}, Key: "pip-linux-amd64-def"},
			},
		},
	))

	got := h.checkProjectDependencies()
	if got.Status != "ERROR" {
		t.Fatalf("Status = %q, want ERROR", got.Status)
	}
	if !strings.Contains(got.Message, "carries no --hash=") {
		t.Fatalf("Message = %q, want the underlying reason", got.Message)
	}
	// The pending one must still be counted: an ERROR on one project must
	// not hide that another is also not ready.
	if !strings.Contains(got.Message, "a further 1 are sound but not yet materialised") {
		t.Fatalf("Message = %q, want the pending count kept", got.Message)
	}
}

// A tree installed for images the project's roles no longer run is refused at
// mount time, so the doctor says so, with the install remedy (design §8.2).
func TestProjectDependencies_StaleImagesWarn(t *testing.T) {
	h := &DoctorHandlers{}
	h.SetDependencyInventory(func() []ProjectDependencyStatus {
		return []ProjectDependencyStatus{{
			ProjectID:   "headmatch",
			Plans:       []projectdeps.Plan{{Entry: projectdeps.Entry{Ecosystem: projectdeps.EcosystemPip}, Key: "pip-k", Materialised: true}},
			StaleImages: map[string][]string{"pip-k": {"vornik-agent:v2"}},
		}}
	})
	got := h.checkProjectDependencies()
	if got.Status != "WARNING" || !strings.Contains(got.Message, "vornik-agent:v2") || !strings.Contains(got.Message, "vornikctl deps install headmatch") {
		t.Fatalf("got %+v", got)
	}
}

// The inventory turns an unreadable marker into a planned Problem, and the
// doctor reports it as ERROR, as the mount path refuses it
// (review-20260925-f900 F2, -05ea finding 1).
func TestProjectDependencies_UnreadableMarkerIsError(t *testing.T) {
	h := &DoctorHandlers{}
	h.SetDependencyInventory(func() []ProjectDependencyStatus {
		return []ProjectDependencyStatus{{
			ProjectID: "headmatch",
			Plans: []projectdeps.Plan{{Entry: projectdeps.Entry{Ecosystem: projectdeps.EcosystemPip}, Key: "pip-k", Materialised: true,
				Problem: errors.New("installed tree's completion marker is unreadable: bad json")}},
		}}
	})
	if got := h.checkProjectDependencies(); got.Status != "ERROR" || !strings.Contains(got.Message, "unreadable") {
		t.Fatalf("got %+v", got)
	}
}

// GitHub #1324: the doctor reads the checkout only, and said OK while every
// task of a project that starts from origin failed for want of its modules.
func TestProjectDependencies1324_SaysThatOriginWasNotRead(t *testing.T) {
	h := &DoctorHandlers{}
	plans := []projectdeps.Plan{{Entry: projectdeps.Entry{Ecosystem: projectdeps.EcosystemGo}, Key: "go-linux-amd64-abc", Materialised: true}}
	h.SetDependencyInventory(inventory(ProjectDependencyStatus{ProjectID: "mission", Upstream: true, Plans: plans}, ProjectDependencyStatus{ProjectID: "plain", Plans: plans}))

	got := h.checkProjectDependencies()
	if got.Status != "OK" || !strings.Contains(got.Message, "tasks of mission may start from") || !strings.Contains(got.Message, "vornikctl deps status") {
		t.Fatalf("%q %s", got.Status, got.Message)
	}
}
