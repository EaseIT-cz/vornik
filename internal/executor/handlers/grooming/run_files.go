package grooming

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
)

// ArtifactLister lists a run's artifacts.
type ArtifactLister interface {
	List(ctx context.Context, filter persistence.ArtifactFilter) ([]*persistence.Artifact, error)
}

// ArtifactOpener reads an artifact's body.
type ArtifactOpener interface {
	Open(ctx context.Context, artifactID string) (io.ReadCloser, error)
}

// runFiles reads the page files a run's agents wrote.
type runFiles struct {
	artifacts ArtifactLister
	store     ArtifactOpener
}

// maxPageBytes bounds one page file read; a page holds at most 30 lines.
const maxPageBytes = 1 << 20

var pageName = regexp.MustCompile(`^triage-(ledger|checked)-p([0-9]+)\.jsonl$`)

// latestByName maps each logical artifact name of the run to its newest
// artifact (a page may be written more than once).
func (f runFiles) latestByName(ctx context.Context, executionID string) (map[string]*persistence.Artifact, error) {
	arts, err := f.artifacts.List(ctx, persistence.ArtifactFilter{ExecutionID: &executionID, PageSize: 1000})
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	out := map[string]*persistence.Artifact{}
	for _, a := range arts {
		name := executor.OriginalArtifactName(a.Name)
		if name != "triage-meta.json" && name != draftReport && !pageName.MatchString(name) {
			continue
		}
		if prev, ok := out[name]; !ok || a.CreatedAt.After(prev.CreatedAt) {
			out[name] = a
		}
	}
	return out, nil
}

func (f runFiles) read(ctx context.Context, a *persistence.Artifact) ([]byte, error) {
	rc, err := f.store.Open(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", a.Name, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, maxPageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", a.Name, err)
	}
	if len(b) > maxPageBytes {
		return nil, fmt.Errorf("%s is over %d bytes", a.Name, maxPageBytes)
	}
	return b, nil
}

func (f runFiles) readLines(ctx context.Context, a *persistence.Artifact) ([]ledgerLine, error) {
	body, err := f.read(ctx, a)
	if err != nil {
		return nil, err
	}
	pg, err := parsePage(body)
	return pg.lines, err
}

// pageFile is a parsed page file.
type pageFile struct {
	pagesDone int // the header's pages_done; 0 without a header
	lines     []ledgerLine
}

// parsePage reads a page file's header and issue lines. Only a blank line and the
// "_ledger" header are skipped. A line that does not parse, or names no
// issue, fails the page: a garbled flag must not pass as "nothing to check"
// (GitHub #1185: a line without "n" was taken for the header).
func parsePage(body []byte) (pageFile, error) {
	var out pageFile
	line := 0
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64<<10), maxPageBytes)
	for sc.Scan() {
		line++
		text := bytes.TrimSpace(sc.Bytes())
		if len(text) == 0 {
			continue
		}
		var l struct {
			ledgerLine
			Header *struct {
				PagesDone int `json:"pages_done"`
			} `json:"_ledger"`
		}
		if err := json.Unmarshal(text, &l); err != nil {
			return pageFile{}, fmt.Errorf("line %d does not parse", line)
		}
		if l.Header != nil {
			out.pagesDone = l.Header.PagesDone
			continue
		}
		if l.N < 1 {
			return pageFile{}, fmt.Errorf("line %d names no issue", line)
		}
		out.lines = append(out.lines, l.ledgerLine)
	}
	return out, sc.Err()
}
