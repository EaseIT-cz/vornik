package service

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1497 (found at review): a wrong bucket showed only when a task lost
// its files. The real client against a server that knows one bucket.
func TestArtifactBucket1497_AWrongBucketIsNamedAtTheStart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if !strings.HasPrefix(r.URL.Path, "/right") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchBucket</Code><Message>none</Message></Error>`))
			return
		}
		_, _ = w.Write([]byte(`<ListBucketResult><Name>right</Name><KeyCount>0</KeyCount></ListBucketResult>`))
	}))
	defer srv.Close()
	for bucket, wantError := range map[string]bool{"right": false, "wrong": true} {
		var log bytes.Buffer
		c := &Container{Config: &config.Config{}, Logger: zerolog.New(&log)}
		plain := false
		c.Config.Storage.Backend = "s3"
		c.Config.Storage.S3 = config.S3StorageConfig{Endpoint: srv.URL, Region: "us-east-1", Bucket: bucket,
			AccessKeyID: "id", SecretAccessKey: "key", UsePathStyle: true, ForceSSL: &plain}
		backend, err := storage.OpenArtifactBackend(context.Background(), c.Config.Storage)
		if err != nil {
			t.Fatal(err)
		}
		c.checkArtifactBackend(backend)
		if got := strings.Contains(log.String(), "artifact bucket cannot be listed"); got != wantError {
			t.Errorf("bucket %q: error logged %v, want %v: %s", bucket, got, wantError, log.String())
		}
	}
}
