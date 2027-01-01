package artifacts_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/artifacts/s3"
	"vornik.io/vornik/internal/artifacts/s3/s3test"
)

// GitHub #1559. With files in S3, deleting the project alpha also deleted those
// of alpha-2 and alphabet, and a bucket prefix "prod" listed the objects of "prod2".
func TestDeleteProjectArtifacts1559_ANamesakeKeepsItsFiles(t *testing.T) {
	ctx := context.Background()
	client := s3test.NewClient()
	open := func(prefix string) *s3.Backend {
		return s3.NewWithClient(s3.Options{Region: "r", Bucket: "b", Prefix: prefix}, client)
	}
	mine, other := open("prod"), open("prod2")
	for _, key := range []string{"alpha/t1/a.md", "alpha/t2/b.md", "alpha-2/t1/a.md", "alphabet/t1/a.md"} {
		for _, b := range []*s3.Backend{mine, other} {
			if _, err := b.Put(ctx, key, strings.NewReader(key)); err != nil {
				t.Fatal(err)
			}
		}
	}
	keys := func(b *s3.Backend) (out []string) {
		if err := b.List(ctx, "", func(o artifacts.ObjectInfo) error { out = append(out, o.Key); return nil }); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := keys(mine); len(got) != 4 {
		t.Errorf("the bucket prefix prod lists %v, want its own 4", got)
	}
	store, err := artifacts.New(artifacts.WithBasePath(t.TempDir()), artifacts.WithBackend(mine))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.DeleteProjectArtifacts(ctx, "alpha"); n != 2 || err != nil {
		t.Errorf("deleted %d files, %v; want alpha's 2", n, err)
	}
	for _, key := range []string{"alpha-2/t1/a.md", "alphabet/t1/a.md"} {
		r, err := mine.Get(ctx, key)
		if err != nil {
			t.Errorf("%s is gone after the deletion of alpha: %v", key, err)
			continue
		}
		if body, _ := io.ReadAll(r); string(body) != key {
			t.Errorf("%s holds %q", key, body)
		}
		_ = r.Close()
	}
	if got := keys(other); len(got) != 4 {
		t.Errorf("the other installation keeps %v, want 4", got)
	}
}
