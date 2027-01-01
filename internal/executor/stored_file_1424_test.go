package executor

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/artifacts/s3"
	"vornik.io/vornik/internal/artifacts/s3/s3test"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1424 (found at review, 2026-12-25): readers of the executor that
// opened a row's path on the disk, over the real S3 backend.
func s3Files(t *testing.T) (*artifacts.Store, *s3test.Client, string) {
	t.Helper()
	base, server := t.TempDir(), s3test.NewClient()
	store, err := artifacts.New(artifacts.WithBasePath(base),
		artifacts.WithBackend(s3.NewWithClient(s3.Options{Region: "r", Bucket: "b"}, server)))
	require.NoError(t, err)
	return store, server, base
}

func TestStoredFile1424_CallFilesAndDecideReadS3(t *testing.T) {
	ctx := context.Background()
	store, server, base := s3Files(t)
	server.Objects["p/e/candidate.patch"] = []byte("the candidate")
	path := base + "/p/e/candidate.patch"

	e := &Executor{artifactStore: store, logger: zerolog.Nop()}
	files, err := e.storeCallFiles(ctx, "p", "callee", []string{"candidate.patch"}, []map[string]string{{"name": "candidate.patch", "sourcePath": path}})
	require.NoError(t, err)
	require.Len(t, files, 1)
	copied, err := store.OpenFile(ctx, "callee", files[0].StoragePath)
	require.NoError(t, err)
	_ = copied.Close()

	child := &persistence.Task{ID: "task_childcand0001", ProjectID: "p", DelegationMode: delegationMode(persistence.DelegationModeParallel)}
	e = newGatherExecutor(&gatherFakeExecRepo{execs: []*persistence.Execution{completedExec("exec_cc1", child.ID, t0)}},
		&gatherFakeArtifactRepo{artifacts: []*persistence.Artifact{artifactFor("exec_cc1", child.ID, "candidate.patch", path)}})
	e.artifactStore = store
	assert.Equal(t, "the candidate", e.childOutputText(ctx, child, "candidate.patch"))
}

// The size limit for staging was checked with a stat, which fails on S3 and
// let every size through; the row's size decides there.
func TestConfineTaskInputArtifacts1424_SizeLimitFromTheRowOnS3(t *testing.T) {
	_, _, base := s3Files(t)
	path := base + "/projA/inputs/a/book.pdf"
	for name, tc := range map[string]struct{ size, staged int64 }{"under": {1024, 1}, "over": {1025, 0}} {
		t.Run(name, func(t *testing.T) {
			payload := []byte(`{"context":{"inputFiles":["` + path + `"],"inputArtifactIDs":["a"],"inputExtractions":[{"name":"book.pdf","extracted_document_id":"d"}]}}`)
			task := &persistence.Task{ID: "t", ProjectID: "projA", Payload: payload}
			e := &Executor{logger: zerolog.Nop(), artifactRepo: &rowRepo{rows: map[string]*persistence.Artifact{
				"a": &persistence.Artifact{ID: "a", ProjectID: "projA", StoragePath: path, SizeBytes: &tc.size}}}}
			got := e.confineTaskInputArtifacts(context.Background(), task, extractTaskInputArtifacts(payload, 0, true, 1024))
			require.Len(t, got, int(tc.staged))
			for _, a := range got {
				assert.NotContains(t, a, stageLimitKey, "the marker is internal")
			}
		})
	}
}
