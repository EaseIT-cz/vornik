package imagemanifest

import (
	"reflect"
	"testing"
)

// The published index, as doctor's record-absent path reads it. buildx
// `provenance: true` adds an attestation manifest under architecture
// "unknown"; it is not a platform and no host can match its digest.
func TestSkopeoIndexReader_ReadsPlatformsOnly(t *testing.T) {
	index := `{"manifests":[
		{"digest":"sha256:` + hex64 + `","platform":{"os":"linux","architecture":"amd64"}},
		{"digest":"sha256:` + hex64b + `","platform":{"os":"linux","architecture":"arm64"}},
		{"digest":"sha256:` + hex64 + `","platform":{"os":"windows","architecture":"arm"}},
		{"digest":"sha256:` + hex64 + `","platform":{"os":"unknown","architecture":"unknown"}}]}`
	var asked []string
	reader := SkopeoIndexReader{Run: func(args ...string) ([]byte, error) {
		asked = args
		return []byte(index), nil
	}}
	got, err := reader.PlatformDigests(AgentImageTag)
	if err != nil {
		t.Fatalf("PlatformDigests: %v", err)
	}
	want := map[string]string{"amd64": "sha256:" + hex64, "arm64": "sha256:" + hex64b}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("digests = %v, want %v", got, want)
	}
	if wantArgs := []string{"inspect", "--raw", "docker://" + AgentImageTag}; !reflect.DeepEqual(asked, wantArgs) {
		t.Errorf("skopeo args = %v, want %v", asked, wantArgs)
	}
}

// A tag that names one image and not an index covers one architecture.
func TestSkopeoIndexReader_RefusesASinglePlatformImage(t *testing.T) {
	reader := SkopeoIndexReader{Run: func(...string) ([]byte, error) {
		return []byte(`{"config":{"digest":"sha256:` + hex64 + `"}}`), nil
	}}
	if _, err := reader.PlatformDigests(AgentImageTag); err == nil {
		t.Fatal("a single-platform manifest was read as an index")
	}
}
