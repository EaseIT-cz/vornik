package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

var (
	provenanceSubject  string
	provenanceArtifact string
)

// subjectProvenanceCmd answers "where did this person's data come from" and
// "which people came in through this file" (GDPR data-subject rights design
// §4.23 item 4, GitHub #472). Read-only, operator-only, no audit record:
// like the other subject verbs it runs on the host with the database's own
// credentials (#961 tracks auditing them all).
var subjectProvenanceCmd = &cobra.Command{
	Use:   "provenance",
	Short: "Show where a subject's data came from, or which subjects came in through an artifact",
	Long: `With --subject, every row linked to the subject with its origin (date,
task, file, channel) and the date it was linked to them. With --artifact,
the subjects linked to that artifact, to text extracted from it, and to
memory derived from either; not to other rows of the same task. An empty
answer means no linked row was derived from that file.`,
	Args: cobra.NoArgs,
	RunE: runSubjectProvenance,
}

func init() {
	subjectProvenanceCmd.Flags().StringVar(&provenanceSubject, "subject", "", "subject id")
	subjectProvenanceCmd.Flags().StringVar(&provenanceArtifact, "artifact", "", "artifact id")
	subjectCmd.AddCommand(subjectProvenanceCmd)
}

func runSubjectProvenance(_ *cobra.Command, _ []string) error {
	if (provenanceSubject == "") == (provenanceArtifact == "") {
		return errors.New("give exactly one of --subject or --artifact")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	repo, audit, closeFn, err := openSubjectRepo(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	// GitHub #961: everything is read, then recorded, then printed; a
	// listing that cannot be recorded is refused (GDPR design §4.29).
	if provenanceSubject != "" {
		items, err := repo.Provenance(ctx, provenanceSubject)
		if err != nil {
			return err
		}
		reach, err := repo.Reach(ctx, provenanceSubject)
		if err != nil {
			return err
		}
		if err := auditSubjectVerb(ctx, audit, "provenance", provenanceSubject, map[string]any{"items": len(items)}); err != nil {
			return fmt.Errorf("provenance not shown: %w", err)
		}
		printSubjectProvenance(os.Stdout, provenanceSubject, items)
		printReach(os.Stdout, reach)
		return nil
	}
	subs, err := repo.SubjectsForArtifact(ctx, provenanceArtifact)
	if err != nil {
		return err
	}
	if err := auditSubjectVerb(ctx, audit, "provenance", provenanceArtifact, map[string]any{"subjects": len(subs)}); err != nil {
		return fmt.Errorf("provenance not shown: %w", err)
	}
	printArtifactSubjects(os.Stdout, provenanceArtifact, subs)
	return nil
}

func dateOrDash(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02")
}

func printSubjectProvenance(w io.Writer, subjectID string, items []datasubject.Item) {
	if len(items) == 0 {
		_, _ = fmt.Fprintf(w, "no rows linked to %s still exist.\n", subjectID)
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "TABLE\tROW\tLINKED ON\tSOURCE\tORIGIN")
	for _, it := range items {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.Table, it.RowID, dateOrDash(it.LinkedOn), it.Source, it.Origin)
	}
	_ = tw.Flush()
}

func printArtifactSubjects(w io.Writer, artifactID string, subs []subjectstore.ArtifactSubject) {
	if len(subs) == 0 {
		_, _ = fmt.Fprintf(w, "no subject is linked to %s, its extracted text or memory derived from them.\n", artifactID)
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "SUBJECT\tNAME\tTABLE\tROW\tLINKED ON")
	for _, s := range subs {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.SubjectID, s.DisplayName, s.Table, s.RowID, dateOrDash(s.LinkedOn))
	}
	_ = tw.Flush()
}

// printReach lists who received calls built from the subject's rows (GDPR
// design §4.24), with what the list does not cover.
func printReach(w io.Writer, r datasubject.Reach) {
	_, _ = fmt.Fprintln(w, "\nRecipients of calls built from these rows (Art 19, Art 15(1)(c)):")
	if len(r.ReceivedBy) == 0 {
		_, _ = fmt.Fprintln(w, "  none recorded")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "  RECIPIENT\tVIA\tFIRST\tLAST\tCALLS\tNOTE")
		for _, rb := range r.ReceivedBy {
			_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%d\t%s\n", rb.Recipient, rb.Via, rb.First, rb.Last, rb.Calls, rb.Note)
		}
		_ = tw.Flush()
	}
	_, _ = fmt.Fprintf(w, "  local calls: %d (on this machine; no recipient)\n", r.LocalCalls)
	for _, n := range r.NotRecorded {
		_, _ = fmt.Fprintf(w, "  not recorded: %d call(s) to %s, made before recipients were recorded\n", n.Calls, n.Model)
	}
	_, _ = fmt.Fprintf(w, "  not traced: %s\n  %s\n", strings.Join(r.Untraced, ", "), r.Basis)
}
