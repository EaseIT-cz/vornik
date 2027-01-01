package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/artifacts/s3/s3test"
)

// stubClient is the in-memory S3 client the tests of other packages use too.
type stubClient = s3test.Client

func newStub() *stubClient { return s3test.NewClient() }

func testBackend(t *testing.T, prefix string) (*Backend, *stubClient) {
	t.Helper()
	stub := newStub()
	b := NewWithClient(Options{Region: "us-east-1", Bucket: "bucket", Prefix: prefix}, stub)
	return b, stub
}

func TestBackend_Put_RoundTrip(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "")
	n, err := b.Put(context.Background(), "p1/x.txt", bytes.NewReader([]byte("hello")))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if n != 5 {
		t.Fatalf("n = %d, want 5", n)
	}
	if aws.ToString(stub.LastPut.Bucket) != "bucket" {
		t.Fatalf("bucket = %q", aws.ToString(stub.LastPut.Bucket))
	}
	if aws.ToString(stub.LastPut.Key) != "p1/x.txt" {
		t.Fatalf("key = %q", aws.ToString(stub.LastPut.Key))
	}
	if !bytes.Equal(stub.Objects["p1/x.txt"], []byte("hello")) {
		t.Fatalf("stored = %q", stub.Objects["p1/x.txt"])
	}
}

func TestBackend_Put_AppliesPrefix(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "vornik/prod")
	if _, err := b.Put(context.Background(), "p1/x.txt", bytes.NewReader([]byte("hi"))); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if aws.ToString(stub.LastPut.Key) != "vornik/prod/p1/x.txt" {
		t.Fatalf("key = %q", aws.ToString(stub.LastPut.Key))
	}
}

func TestBackend_Put_EmptyKey(t *testing.T) {
	t.Parallel()
	b, _ := testBackend(t, "")
	if _, err := b.Put(context.Background(), "", bytes.NewReader(nil)); err == nil {
		t.Fatal("expected empty-key error")
	}
}

func TestBackend_Put_PropagatesError(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "")
	stub.PutErr = errors.New("boom")
	_, err := b.Put(context.Background(), "k", bytes.NewReader([]byte("v")))
	if err == nil || !strings.Contains(err.Error(), "put") {
		t.Fatalf("err = %v", err)
	}
}

func TestBackend_Get_RoundTrip(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "vornik")
	stub.Objects["vornik/k"] = []byte("hello")
	rc, err := b.Get(context.Background(), "k")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, _ := io.ReadAll(rc)
	if string(got) != "hello" {
		t.Fatalf("got %q", got)
	}
}

func TestBackend_Get_NotFound(t *testing.T) {
	t.Parallel()
	b, _ := testBackend(t, "")
	_, err := b.Get(context.Background(), "missing")
	if !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestBackend_Get_OtherError(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "")
	stub.GetErr = errors.New("network bad")
	_, err := b.Get(context.Background(), "k")
	if errors.Is(err, artifacts.ErrNotFound) {
		t.Fatal("unexpected ErrNotFound for network error")
	}
	if err == nil {
		t.Fatal("expected an error")
	}
}

func TestBackend_Delete_Idempotent(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "")
	stub.Objects["k"] = []byte("v")
	if err := b.Delete(context.Background(), "k"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// Second Delete: stub returns no error (matches S3 semantics).
	if err := b.Delete(context.Background(), "k"); err != nil {
		t.Fatalf("Delete idempotent: %v", err)
	}
}

func TestBackend_Delete_PropagatesError(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "")
	stub.DeleteErr = errors.New("permission denied")
	if err := b.Delete(context.Background(), "k"); err == nil {
		t.Fatal("expected error")
	}
}

func TestBackend_Exists(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "p")
	stub.Objects["p/k"] = []byte("x")
	ok, err := b.Exists(context.Background(), "k")
	if err != nil || !ok {
		t.Fatalf("Exists existing: ok=%v err=%v", ok, err)
	}
	ok, err = b.Exists(context.Background(), "missing")
	if err != nil || ok {
		t.Fatalf("Exists missing: ok=%v err=%v", ok, err)
	}
}

func TestBackend_Exists_OtherError(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "")
	stub.HeadErr = errors.New("network")
	_, err := b.Exists(context.Background(), "k")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestBackend_Stat(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "")
	stub.Objects["k"] = []byte("hello")
	info, err := b.Stat(context.Background(), "k")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Size != 5 || info.Key != "k" || info.ETag != "abc" {
		t.Fatalf("Stat info = %+v", info)
	}
}

func TestBackend_Stat_NotFound(t *testing.T) {
	t.Parallel()
	b, _ := testBackend(t, "")
	_, err := b.Stat(context.Background(), "missing")
	if !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestBackend_Stat_OtherError(t *testing.T) {
	t.Parallel()
	b, stub := testBackend(t, "")
	stub.HeadErr = errors.New("network")
	_, err := b.Stat(context.Background(), "k")
	if errors.Is(err, artifacts.ErrNotFound) {
		t.Fatal("got ErrNotFound for network err")
	}
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestBackend_ContextCancelled(t *testing.T) {
	t.Parallel()
	b, _ := testBackend(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Put(ctx, "k", bytes.NewReader([]byte("x"))); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put: %v", err)
	}
	if _, err := b.Get(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get: %v", err)
	}
	if err := b.Delete(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := b.Exists(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Exists: %v", err)
	}
	if _, err := b.Stat(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stat: %v", err)
	}
}

func TestIsNotFound(t *testing.T) {
	t.Parallel()
	if !isNotFound(&s3types.NoSuchKey{}) {
		t.Fatal("NoSuchKey should be not-found")
	}
	if !isNotFound(&s3types.NotFound{}) {
		t.Fatal("NotFound should be not-found")
	}
	if isNotFound(errors.New("other")) {
		t.Fatal("plain error should not be not-found")
	}
	if isNotFound(nil) {
		t.Fatal("nil should not be not-found")
	}
}
