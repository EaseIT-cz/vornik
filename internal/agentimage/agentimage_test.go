package agentimage

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/imagemanifest"
)

const commit = "c7c80cb370000000000000000000000000000000"

func TestJudge(t *testing.T) {
	rel := Release{Name: "2027.1.0", Commit: commit}
	for name, c := range map[string]struct {
		rel  Release
		img  Image
		want Verdict
	}{
		"no release":                   {Release{}, Image{Present: true, Version: "2026.12.7"}, NotJudged},
		"a development daemon":         {Release{Name: "2026.12.6-326-g975701202"}, Image{}, NotJudged},
		"this release":                 {rel, Image{Present: true, Version: "2027.1.0"}, Right},
		"built here from its source":   {rel, Image{Present: true, Version: "2027.1.0-dirty", Revision: commit}, Right},
		"the October build of demo":    {rel, Image{Present: true, Version: "main-5712c85d531a"}, Outdated},
		"the release before":           {rel, Image{Present: true, Version: "2026.12.7"}, Outdated},
		"a newer release, rolled back": {rel, Image{Present: true, Version: "2027.1.1"}, Outdated},
		"no image":                     {rel, Image{}, Missing},
		"a local build":                {rel, Image{Present: true, Version: "2026.12.6-326-g975701202"}, BuiltHere},
		"an image without labels":      {rel, Image{Present: true}, BuiltHere},
		"no commit, no label":          {Release{Name: "2027.1.0"}, Image{Present: true}, BuiltHere},
	} {
		require.Equal(t, c.want, Judge(c.rel, c.img), name)
	}
}

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return b
}

// The files are the ones releases 2026.12.6 and 2026.12.7 published.
func TestVerifiedDigest(t *testing.T) {
	text, sig := testdata(t, "2026.12.7.txt"), testdata(t, "2026.12.7.txt.asc")
	got, err := verifiedDigest(releaseKey, text, sig, "2026.12.7", "arm64")
	require.NoError(t, err)
	require.Equal(t, "sha256:c6979e0c10812abcd6e0405e72786a395190a03c5b485c67fe8cbfcf82676c62", got)

	other, err := openpgp.NewEntity("another key", "", "", nil)
	require.NoError(t, err)
	var foreign bytes.Buffer
	require.NoError(t, openpgp.ArmoredDetachSign(&foreign, other, bytes.NewReader(text), nil))

	for name, c := range map[string]struct {
		text, sig     []byte
		release, arch string
	}{
		"another key":                          {text, foreign.Bytes(), "2026.12.7", "arm64"},
		"changed text":                         {bytes.Replace(text, []byte("c6979e0c"), []byte("c6979e0d"), 1), sig, "2026.12.7", "arm64"},
		"text added after the signed part":     {append(bytes.Clone(text), "x"...), sig, "2026.12.7", "arm64"},
		"another release's text":               {testdata(t, "2026.12.6.txt"), sig, "2026.12.7", "arm64"},
		"an older release's file, well signed": {testdata(t, "2026.12.6.txt"), testdata(t, "2026.12.6.txt.asc"), "2026.12.7", "arm64"},
		"an architecture nobody built":         {text, sig, "2026.12.7", "riscv64"},
		"no signature":                         {text, nil, "2026.12.7", "arm64"},
	} {
		_, err := verifiedDigest(releaseKey, c.text, c.sig, c.release, c.arch)
		require.Error(t, err, name)
	}
}

func TestReleaseKeyIsTheOneWeSignWith(t *testing.T) {
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(releaseKey))
	require.NoError(t, err)
	require.Len(t, ring, 1)
	require.Equal(t, "56612C45204310A0E16CDD002D0C260EBAE8357D", strings.ToUpper(hexOf(ring[0].PrimaryKey.Fingerprint)))
	block, err := armor.Decode(bytes.NewReader(releaseKey))
	require.NoError(t, err)
	require.Equal(t, openpgp.PublicKeyType, block.Type, "never the private half")
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	var out strings.Builder
	for _, c := range b {
		out.WriteByte(digits[c>>4])
		out.WriteByte(digits[c&15])
	}
	return out.String()
}

func TestSignedDigests_ReadsTheRelease(t *testing.T) {
	big := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case big:
			_, _ = w.Write(make([]byte, maxFile+1))
		case r.URL.Path == "/2026.12.7/vornik-agent-digests.txt":
			_, _ = w.Write(testdata(t, "2026.12.7.txt"))
		case r.URL.Path == "/2026.12.7/vornik-agent-digests.txt.asc":
			_, _ = w.Write(testdata(t, "2026.12.7.txt.asc"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	read := SignedDigests(srv.Client(), srv.URL)
	got, err := read(context.Background(), "2026.12.7", "amd64")
	require.NoError(t, err)
	require.Equal(t, "sha256:dc806d8eaca7fde4ffd70a01997faecc5bcbfd8174dc0e92661bd3e7cdf95ade", got)
	_, err = read(context.Background(), "2027.1.0", "amd64")
	require.ErrorIs(t, err, ErrNotPublished)
	big = true
	_, err = read(context.Background(), "2026.12.7", "amd64")
	require.ErrorContains(t, err, "larger than")
}

// fakeStore maps names to images. A pull adds the release's image under its
// digest reference.
type fakeStore struct {
	images    map[string]Image
	pulled    Image
	fail      string // the operation that fails
	during    func()
	beforeTag func()
	calls     []string
}

func (f *fakeStore) Inspect(_ context.Context, ref string) (Image, error) {
	if f.fail == "inspect" {
		return Image{}, errors.New("podman: boom")
	}
	return f.images[ref], nil
}

func (f *fakeStore) Pull(_ context.Context, ref string) error {
	f.calls = append(f.calls, "pull "+ref)
	if f.fail == "pull" {
		return errors.New("no route")
	}
	f.images[ref] = f.pulled
	if f.during != nil {
		f.during()
	}
	return nil
}

func (f *fakeStore) Tag(_ context.Context, source, target string) error {
	if f.fail == "tag "+target {
		return errors.New("tag refused")
	}
	if f.beforeTag != nil {
		f.beforeTag()
	}
	for _, img := range f.images {
		if img.ID == source {
			f.images[target] = img
			return nil
		}
	}
	img, ok := f.images[source]
	if !ok {
		return errors.New("no such image: " + source)
	}
	f.images[target] = img
	return nil
}

var (
	rel     = Release{Name: "2027.1.0", Commit: commit}
	october = Image{Present: true, ID: "0c70be4", Version: "main-5712c85d531a"}
	digest  = "sha256:" + strings.Repeat("ab", 32)
	signed  = Image{Present: true, ID: "516ed", Version: "2027.1.0", Digests: []string{"sha256:list", digest}}
)

func digestIs(d string, err error) Digests {
	return func(_ context.Context, release, arch string) (string, error) {
		if release != rel.Name || arch != runtime.GOARCH {
			return "", errors.New("asked for " + release + "/" + arch)
		}
		return d, err
	}
}

// GitHub #1291: demo ran an agent of October under release 2026.12.7.
func TestEnsure_AnOldAgentIsReplacedAndKept(t *testing.T) {
	s := &fakeStore{images: map[string]Image{Latest: october}, pulled: signed}
	res, err := Ensure(context.Background(), rel, s, digestIs(digest, nil), Replace)
	require.NoError(t, err)
	require.Equal(t, Result{Verdict: Outdated, Found: october, Installed: digest}, res)
	require.Equal(t, signed, s.images[Latest])
	require.Equal(t, october, s.images[Previous])
	require.Equal(t, []string{"pull ghcr.io/easeit-cz/vornik-agent@" + digest}, s.calls, "by digest, never by tag")

	res, err = Ensure(context.Background(), rel, s, digestIs(digest, nil), Replace)
	require.NoError(t, err)
	require.Equal(t, Right, res.Verdict)
	require.Equal(t, october, s.images[Previous])
}

func TestEnsure_AFailureChangesNothing(t *testing.T) {
	for _, step := range []string{"inspect", "digest", "pull", "tag " + Previous, "tag " + Latest} {
		s := &fakeStore{images: map[string]Image{Latest: october}, pulled: signed, fail: step}
		var derr error
		if step == "digest" {
			derr = ErrNotPublished
		}
		res, err := Ensure(context.Background(), rel, s, digestIs(digest, derr), Replace)
		require.Error(t, err, step)
		require.Empty(t, res.Installed, step)
		require.Equal(t, october, s.images[Latest], step)
	}
}

func TestEnsure_LeavesAlone(t *testing.T) {
	for _, img := range []Image{signed, {Present: true, Version: "2026.12.6-326-g975701202"}, {Present: true}} {
		s := &fakeStore{images: map[string]Image{Latest: img}, pulled: signed}
		_, err := Ensure(context.Background(), rel, s, digestIs(digest, nil), Replace)
		require.NoError(t, err)
		require.Empty(t, s.calls)
	}
}

func TestEnsure_MissingImage(t *testing.T) {
	s := &fakeStore{images: map[string]Image{}, pulled: signed}
	res, err := Ensure(context.Background(), rel, s, digestIs(digest, nil), Replace)
	require.NoError(t, err)
	require.Equal(t, digest, res.Installed)
	require.Equal(t, signed, s.images[Latest])
	require.NotContains(t, s.images, Previous)
}

// vornik-cloud's upgrade or doctor --fix may finish first.
func TestEnsure_AnotherWriterFinishedFirst(t *testing.T) {
	s := &fakeStore{images: map[string]Image{Latest: october}, pulled: signed}
	s.during = func() { s.images[Previous], s.images[Latest] = october, signed }
	res, err := Ensure(context.Background(), rel, s, digestIs(digest, nil), Replace)
	require.NoError(t, err)
	require.Equal(t, Right, res.Verdict)
	require.Equal(t, october, s.images[Previous])
}

// Review of GitHub #1291: a second writer that switches after our last look must
// not cost the old image its name, or there is nothing to go back to.
func TestEnsure_AnotherWriterSwitchesBetweenOurTags(t *testing.T) {
	s := &fakeStore{images: map[string]Image{Latest: october, "kept": october}, pulled: signed}
	s.beforeTag = func() { s.images[Previous], s.images[Latest] = october, signed }
	_, err := Ensure(context.Background(), rel, s, digestIs(digest, nil), Replace)
	require.NoError(t, err)
	require.Equal(t, signed, s.images[Latest])
	require.Equal(t, october, s.images[Previous])
}

// A label is a claim: an image built from ours inherits it.
func TestEnsure_AnImageThatOnlyNamesTheRelease(t *testing.T) {
	derived := Image{Present: true, Version: "2027.1.0", Digests: []string{"sha256:" + strings.Repeat("cd", 32)}}
	s := &fakeStore{images: map[string]Image{Latest: derived}, pulled: signed}
	res, err := Ensure(context.Background(), rel, s, digestIs(digest, nil), Replace)
	require.NoError(t, err)
	require.Equal(t, NotSigned, res.Verdict)
	require.Empty(t, s.calls, "the daemon reports it and leaves it")

	res, err = Ensure(context.Background(), rel, s, digestIs(digest, nil), Force)
	require.NoError(t, err)
	require.Equal(t, digest, res.Installed)
	require.Equal(t, derived, s.images[Previous])

	s = &fakeStore{images: map[string]Image{Latest: derived}}
	res, err = Ensure(context.Background(), rel, s, digestIs("", errors.New("offline")), Replace)
	require.NoError(t, err)
	require.Equal(t, Right, res.Verdict)
	require.Contains(t, res.Unverified, "offline", "not compared is said, not hidden")
}

func TestEnsure_Modes(t *testing.T) {
	local := Image{Present: true, Version: "2026.12.6-326-g975701202"}
	fromSource := Image{Present: true, Version: "2027.1.0", Revision: commit}
	never := func(context.Context, string, string) (string, error) {
		t.Fatal("a request left the host")
		return "", nil
	}
	s := &fakeStore{images: map[string]Image{Latest: october}, pulled: signed}
	res, err := Ensure(context.Background(), rel, s, never, Report)
	require.NoError(t, err)
	require.Equal(t, Outdated, res.Verdict)
	require.Empty(t, s.calls)

	s.images[Latest] = fromSource
	res, err = Ensure(context.Background(), rel, s, never, Force)
	require.NoError(t, err)
	require.Equal(t, Right, res.Verdict, "built here from this release's source: nothing to compare")

	s.images[Latest] = local
	res, err = Ensure(context.Background(), rel, s, digestIs(digest, nil), Force)
	require.NoError(t, err)
	require.Equal(t, digest, res.Installed)
	require.Equal(t, local, s.images[Previous])

	res, err = Ensure(context.Background(), Release{Name: "dev"}, s, never, Force)
	require.NoError(t, err)
	require.Equal(t, NotJudged, res.Verdict)
}

func TestEnsure_ASignedImageOfAnotherVersionIsNotInstalled(t *testing.T) {
	s := &fakeStore{images: map[string]Image{Latest: october}, pulled: Image{Present: true, Version: "main-0123456789ab"}}
	_, err := Ensure(context.Background(), rel, s, digestIs(digest, nil), Replace)
	require.ErrorContains(t, err, "names version")
	require.Equal(t, october, s.images[Latest])
}

func TestParse(t *testing.T) {
	img, err := Parse([]byte(`{"Id":"a1","Labels":{"org.opencontainers.image.version":"2026.12.6","org.opencontainers.image.revision":"abc"},"RepoDigests":["ghcr.io/easeit-cz/vornik-agent@sha256:1be0","ghcr.io/easeit-cz/vornik-agent@sha256:a0a3"]}`))
	require.NoError(t, err)
	require.Equal(t, Image{Present: true, ID: "a1", Version: "2026.12.6", Revision: "abc", Digests: []string{"sha256:1be0", "sha256:a0a3"}}, img)
	img, err = Parse([]byte(`{"Id":"a1","Labels":null,"RepoDigests":null}`))
	require.NoError(t, err)
	require.Equal(t, Image{Present: true, ID: "a1"}, img)
	for _, bad := range []string{"boom", `{"Labels":null}`} {
		_, err = Parse([]byte(bad))
		require.Error(t, err, bad)
	}
}

func TestPackagedRelease(t *testing.T) {
	rec := &imagemanifest.ReleaseRecord{Release: "2027.1.0", Images: []imagemanifest.ImageRecord{{SourceCommit: commit}}}
	got, ok := PackagedRelease(rec, "2027.1.0")
	require.True(t, ok)
	require.Equal(t, rel, got)
	for name, c := range map[string]struct {
		rec *imagemanifest.ReleaseRecord
		v   string
	}{"no package": {nil, "2027.1.0"}, "upgraded, not restarted": {rec, "2026.12.7"}, "a development build": {rec, "2027.1.0-3-gabc"}} {
		_, ok := PackagedRelease(c.rec, c.v)
		require.False(t, ok, name)
	}
}
