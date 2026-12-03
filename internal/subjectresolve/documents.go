package subjectresolve

// The extracted-document half of the free-text backstop (GitHub #477, GDPR
// design §4.25.2 item 3). An extracted document's text is in section files,
// not in the database, so the scan lists the documents in SQL (the
// restriction predicate in the WHERE) and reads their sections from disk,
// bounded, and says how many it did not read and why.

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"vornik.io/vornik/internal/extractor"
	"vornik.io/vornik/internal/persistence"
)

// Scan bounds (design §4.25.2 item 3).
const (
	ScanNewestDocuments   = 200
	ScanMaxDocumentBytes  = 2 << 20
	ScanMaxBytesPerSearch = 32 << 20
)

// DocumentMention is one document whose text contains a searched term: the
// first matching section.
type DocumentMention struct {
	DocumentID, ProjectID, SectionID, ExtractedAt string
	// Text is the matching section, for the page to cut a bounded snippet
	// from; never rendered whole.
	Text             string
	LinkedHereSource string
	OtherSubjects    int
}

// DocumentScan is a scan's mentions and its denominator: of InScope
// documents, Searched were read through; the rest are counted by reason, so
// an unread document is never reported as clean.
type DocumentScan struct {
	Mentions                                                          []DocumentMention
	InScope, Searched, Oversize, BeyondNewest, OverBudget, Unreadable int
}

// DocumentScanQuery names the subject, project and terms; DocumentID makes it
// the re-check of one document's confirm, which reads that document under
// the per-document cap only (review 5258 N2).
type DocumentScanQuery struct {
	SubjectID, ProjectID, DocumentID string
	Terms                            []string
}

// ScanDocuments runs the scan.
func ScanDocuments(ctx context.Context, list persistence.SubjectDocumentList, q DocumentScanQuery) (DocumentScan, error) {
	limit, budget := ScanNewestDocuments, int64(ScanMaxBytesPerSearch)
	if q.DocumentID != "" {
		limit, budget = 1, ScanMaxDocumentBytes
	}
	docs, inScope, err := list.ListDocuments(ctx, persistence.SubjectDocumentQuery{SubjectID: q.SubjectID,
		ProjectID: q.ProjectID, DocumentID: q.DocumentID, Limit: limit})
	if err != nil {
		return DocumentScan{}, err
	}
	out := DocumentScan{InScope: inScope, BeyondNewest: max(inScope-len(docs), 0)}
	terms := lowerTerms(q.Terms)
	for _, d := range docs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if d.TotalTextBytes > ScanMaxDocumentBytes {
			out.Oversize++
			continue
		}
		m, outcome, used := scanDocument(d, terms, budget)
		budget -= used
		switch outcome {
		case scanRead:
			out.Searched++
			if m != nil {
				out.Mentions = append(out.Mentions, *m)
			}
		case scanOversize:
			out.Oversize++
		case scanOverBudget:
			out.OverBudget++
		default:
			out.Unreadable++
		}
	}
	return out, nil
}

type scanOutcome int

const (
	scanRead scanOutcome = iota
	scanOversize
	scanOverBudget
	scanUnreadable
)

// scanDocument reads one document's sections until a term matches. Each
// section is charged with its file's real size before it is read (the
// stored total_text_bytes can understate it, review 5258 N1); a section past
// the remaining budget, or the per-document cap, is not read.
func scanDocument(d persistence.SubjectDocument, terms []string, budget int64) (*DocumentMention, scanOutcome, int64) {
	var outline []struct {
		SectionID string `json:"section_id"`
	}
	if err := json.Unmarshal([]byte(d.Outline), &outline); err != nil {
		return nil, scanUnreadable, 0
	}
	var used int64
	for _, sec := range outline {
		path, err := extractor.SectionPath(d.StoragePath, sec.SectionID)
		if err != nil {
			return nil, scanUnreadable, used
		}
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() {
			return nil, scanUnreadable, used
		}
		switch {
		case used+fi.Size() > ScanMaxDocumentBytes:
			return nil, scanOversize, used
		case used+fi.Size() > budget:
			return nil, scanOverBudget, used
		}
		// The file can change between the stat and the read; the read is
		// re-measured below, and SectionPath has already refused a path
		// that resolves outside the sections directory (safepath.JoinUnder
		// resolves symlinks before its containment check).
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, scanUnreadable, used
		}
		used += int64(len(raw))
		text := string(raw)
		if containsAny(strings.ToLower(text), terms) {
			return &DocumentMention{DocumentID: d.ID, ProjectID: d.ProjectID, SectionID: sec.SectionID,
				ExtractedAt: d.ExtractedAt, Text: text, LinkedHereSource: d.LinkedHereSource,
				OtherSubjects: d.OtherSubjects}, scanRead, used
		}
	}
	return nil, scanRead, used
}

func lowerTerms(terms []string) []string {
	out := make([]string, 0, len(terms))
	for _, t := range terms {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func containsAny(hay string, terms []string) bool {
	for _, t := range terms {
		if strings.Contains(hay, t) {
			return true
		}
	}
	return false
}
