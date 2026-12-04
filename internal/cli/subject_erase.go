package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/subjectresolve"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/erasure"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/internal/storage"
)

// `vornikctl subject erase` — GDPR Art 17, increment 5 slice 5b.
//
// Preview first, then confirm. Erasure is irreversible and "run it and find out"
// is not an acceptable interface for it, which is the same discipline
// `vornikctl erase artifact` already applies to a single artifact.

var subjectEraseCmd = &cobra.Command{
	Use:   "erase <request-id>",
	Short: "Carry out an Article 17 erasure for a verified request",
	Long: `Erase the personal data held about a subject, for a verified erasure request.

Shows the plan and asks for confirmation before destroying anything.

THE GROUND DECIDES WHAT HAPPENS TO SHARED RECORDS. A record that also concerns
another person cannot be half-deleted, so the Art 17(1) limb recorded at intake
selects the treatment:

  Art 17(1)(a)  no longer necessary          → shared records REDACTED
  Art 17(1)(b)  consent withdrawn            → shared records REDACTED
  Art 17(1)(c)  Art 21 objection             → shared records REDACTED
  Art 17(1)(d)  unlawfully processed         → shared records DELETED IN FULL
  Art 17(1)(e)  legal obligation to erase    → shared records DELETED IN FULL
  Art 17(1)(f)  child information services   → shared records REDACTED

Under (d) and (e) the controller has no discretion to keep any part, so another
person's context is lost too. Under the others, redaction honours this subject
while preserving theirs.

HOW REDACTION WORKS, AND WHAT IT DOES NOT PROMISE. A shared record is rewritten by
a model to remove this subject while preserving everyone else, then VERIFIED
mechanically: if any of the subject's identifiers survives in the rewrite it is
discarded and the record is left untouched. You review each rewrite before it is
committed (use --apply to skip that, which is recorded against the request).

The guarantee is that the subject's KNOWN IDENTIFIERS are gone. It is not that no
combination of remaining details could still be associated with them — pronouns,
role references and quasi-identifiers are outside what any mechanical check
reaches, and the subject-facing report says so.

Records that cannot be redacted safely are reported as DEFERRED and are NOT
erased — the request is deliberately left un-actioned so it still shows as live,
because marking it complete while data remains would put a false completion in
the accountability ledger.

The report names what was retained under an exemption and why. A subject told
"erased" while records remain has been misled.`,
	Args: cobra.ExactArgs(1),
	RunE: runSubjectErase,
}

// erasureGroundHelp lists the valid --ground values for an error message.
func erasureGroundHelp() string {
	grounds := []datasubject.ErasureGround{
		datasubject.GroundNoLongerNecessary,
		datasubject.GroundConsentWithdrawn,
		datasubject.GroundObjection,
		datasubject.GroundUnlawfulProcessing,
		datasubject.GroundLegalObligation,
		datasubject.GroundChildServices,
	}
	var b strings.Builder
	for _, g := range grounds {
		note := ""
		if g.RemovesRetentionDiscretion() {
			note = "  [shared records deleted in full]"
		}
		fmt.Fprintf(&b, "  %-34s %s — %s%s\n", g, g.Article(), g.Label(), note)
	}
	return b.String()
}

// artifactRowStore adapts the artifact repository to erasure.ArtifactStore.
//
// The Art 17 path must remove the uploaded file and its row, not only the data
// derived from them: the upload is the most direct copy of the subject's data and
// its filename is often personal data by itself.
type artifactRowStore struct {
	repo *postgres.ArtifactRepository
}

func (a artifactRowStore) ArtifactStoragePath(ctx context.Context, id string) (string, error) {
	art, err := a.repo.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if art == nil {
		return "", nil
	}
	return art.StoragePath, nil
}

func (a artifactRowStore) DeleteArtifactRow(ctx context.Context, id string) error {
	return a.repo.Delete(ctx, id)
}

// cascadeEraser adapts the erasure service to datasubject.ArtifactEraser.
type cascadeEraser struct {
	svc *erasure.Service
}

func (c cascadeEraser) EraseArtifact(
	ctx context.Context, artifactID string,
) (datasubject.ArtifactErasureCounts, error) {
	res, err := c.svc.EraseIncludingArtifact(ctx, artifactID)
	if err != nil {
		return datasubject.ArtifactErasureCounts{}, err
	}
	return datasubject.ArtifactErasureCounts{
		ChunksDeleted:            res.ChunksDeleted,
		GraphEntitiesDeleted:     res.Derived.Entities,
		GraphEdgesDeleted:        res.Derived.Edges,
		QuarantinedCopiesDeleted: res.Derived.Quarantined,
	}, nil
}

func runSubjectErase(_ *cobra.Command, args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	deps, closeFn, err := openErasureDeps(ctx)
	if err != nil {
		return err
	}
	defer closeFn()

	req, err := deps.Repo.GetRequest(ctx, args[0])
	if err != nil {
		return err
	}
	plan, err := buildErasurePlan(ctx, deps.Repo, req)
	if err != nil {
		return err
	}

	printErasurePlan(plan)

	// Before the confirmation, not after: this is the last moment the operator
	// can widen coverage, and an erasure that reports success while prose
	// records naming the subject survive is the exact failure §5.1 warns about.
	if ids, idErr := deps.Repo.ListIdentifiers(ctx, req.SubjectID); idErr == nil {
		warnIfKGUnresolved(ids, req)
	}

	if len(plan.Actions) == 0 {
		fmt.Println("\nNothing identifiable about this subject was found — nothing to erase.")
		fmt.Println("The request is left open: record the outcome with 'subject refuse' or close it once")
		fmt.Println("the subject has been told what the search covered.")
		return nil
	}

	// Before the confirmation: a plan that can leave the subject's data in
	// other people's messages needs this request's assessment (#346 Q2).
	if err := assessResidual(plan, subjectResidualAssessment, subjectAssessedBy, time.Now().UTC()); err != nil {
		return err
	}

	if !subjectEraseYes {
		fmt.Print("\nType 'erase' to proceed (this cannot be undone): ")
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(answer) != "erase" {
			fmt.Println("Aborted. Nothing was deleted.")
			return nil
		}
	}

	exec, err := newSubjectExecutor(deps, req.ID)
	if err != nil {
		return err
	}
	res, execErr := exec.Execute(ctx, plan)
	// GitHub #961: recorded right after the erasure runs, completed or not:
	// rows a partial run deleted are gone, and a deletion of personal data
	// with no record of it is the gap (GDPR design §4.29, the §4.13 rule).
	if err := auditSubjectChange(ctx, deps.Audit, "erase", req.ID, map[string]any{
		"actions": len(plan.Actions), "delete": plan.DeleteCount(), "redact": plan.RedactCount(),
		"completed": execErr == nil}); err != nil {
		if execErr != nil {
			return errors.Join(execErr, err)
		}
		return err
	}
	if res != nil {
		attachErasureResiduals(ctx, deps, req, plan, res)
		printErasureResult(res)
		if err := writeErasureReport(ctx, plan, res, &req, deps.Repo); err != nil {
			return err
		}
	}
	return execErr
}

func printErasurePlan(p *datasubject.ErasurePlan) {
	fmt.Printf("Erasure plan for subject %s (request %s)\n", p.SubjectID, p.RequestID)
	fmt.Printf("Ground: %s — %s\n", p.GroundCite, p.Ground.Label())
	if p.Ground.RemovesRetentionDiscretion() {
		fmt.Println("        this ground leaves NO discretion to retain, so records that also")
		fmt.Println("        concern other people are deleted in full, not redacted.")
	}
	fmt.Printf("\n%d record(s): %d to delete, %d to redact\n",
		len(p.Actions), p.DeleteCount(), p.RedactCount())
	for _, a := range p.Actions {
		fmt.Printf("  %-8s %-24s %s\n", a.Disposition, a.Table, a.RowID)
	}
	if len(p.RetainedCategories) > 0 {
		fmt.Println("\nRetained under an exemption (NOT erased):")
		names := make([]string, 0, len(p.RetainedCategories))
		for t := range p.RetainedCategories {
			names = append(names, t)
		}
		sort.Strings(names)
		for _, t := range names {
			fmt.Printf("  %-24s %s\n", t, p.RetainedCategories[t])
		}
	}
}

// shortHash trims a content hash for terminal output; the full pair lives in the
// stored report, which is the auditable copy.
func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func printErasureResult(r *datasubject.ErasureResult) {
	fmt.Printf("\nErased: %d row(s), %d artifact(s), %d derived memory chunk(s).\n",
		r.RowsDeleted, r.ArtifactsErased, r.DerivedChunksDeleted)
	// Always printed, including the zeros. These rows survived erasures we
	// reported as complete until 2026-08-21, so silence about them is the one
	// thing this line cannot do.
	fmt.Printf("Derived data: %d knowledge entit(ies), %d graph edge(s), "+
		"%d quarantined pre-ingest cop(ies).\n",
		r.DerivedGraphEntitiesDeleted, r.DerivedGraphEdgesDeleted, r.QuarantinedCopiesDeleted)
	// The assembled black-box traces copy task messages and audit rows; every
	// erasure evicts them (#415 item 3, Art 17 design §15.12). Printed with its
	// status so "0 evicted" and "never ran" read differently.
	fmt.Printf("Cached black-box traces: %d evicted (%s).\n",
		r.AssembledTracesEvicted, r.AssembledTraceCache)
	if len(r.Redacted) > 0 {
		fmt.Printf("Redacted: %d shared record(s) rewritten to remove this subject while "+
			"preserving other people's data.\n", len(r.Redacted))
		for _, a := range r.Redacted {
			bypass := ""
			if a.ReviewBypassed {
				bypass = "  [APPLIED WITHOUT REVIEW]"
			}
			fmt.Printf("  REDACTED  %s/%s  %s → %s%s\n",
				a.Table, a.RowID, shortHash(a.BeforeHash), shortHash(a.AfterHash), bypass)
		}
	}
	for _, c := range r.CollisionDeleted {
		fmt.Printf("  REMOVED   %s/%s — after redaction it duplicated %s\n",
			c.Table, c.RowID, c.SurvivorID)
	}
	for _, d := range r.Deferred {
		fmt.Printf("  DEFERRED  %s/%s — %s\n", d.Table, d.RowID, d.Reason)
	}
	for _, f := range r.Failed {
		fmt.Printf("  FAILED    %s/%s — %s\n", f.Table, f.RowID, f.Err)
	}
	if !r.Complete() {
		fmt.Println("\nThis erasure is INCOMPLETE. The request is left un-actioned so it still shows")
		fmt.Println("as live in 'subject requests' — marking it complete while data remains would")
		fmt.Println("record a false completion in the accountability ledger.")
	}
}

// writeErasureReport emits the report and, ONLY when the erasure completed,
// actions the request.
func writeErasureReport(
	ctx context.Context, plan *datasubject.ErasurePlan, res *datasubject.ErasureResult,
	req *datasubject.Request, repo *postgres.DataSubjectRepository,
) error {
	// The narrative is what the SUBJECT reads; plan and result are what an auditor
	// reads. Both go in the stored report, and the narrative comes first because a
	// report whose honest summary is buried under two pages of row ids is honest
	// only in a technical sense (§7). A re-run keeps every earlier run's report
	// (#900, GDPR design §4.6.1): the rows an earlier run deleted took their links
	// with them, so its report is the only record of them. The top level is always
	// the latest run: the Art 12(3) escalation pass reads its deferrals from there.
	report := struct {
		Narrative datasubject.SubjectNarrative `json:"subject_narrative"`
		Plan      *datasubject.ErasurePlan     `json:"plan"`
		Result    *datasubject.ErasureResult   `json:"result"`
	}{res.Narrative(plan), plan, res}

	blob, err := reportWithRuns(ctx, repo, req.ID, report)
	if err != nil {
		return fmt.Errorf("store erasure report: %w", err)
	}
	sum := sha256.Sum256(blob)
	hash := "sha256:" + hex.EncodeToString(sum[:])

	// Store the report ALWAYS, and before anything else — including for an
	// incomplete erasure, where it is the record of what was deferred and why.
	// --out is a convenience for handing a copy to the subject, never the only
	// place the evidence lives: a report that exists solely because someone
	// remembered a flag is not accountability.
	if err := repo.SaveRequestReport(ctx, req.ID, string(blob), hash); err != nil {
		return fmt.Errorf("store erasure report: %w", err)
	}
	fmt.Printf("\nreport stored against request %s (hash %s)\n", req.ID, hash)

	if subjectOutPath != "" {
		if err := os.WriteFile(subjectOutPath, blob, 0o600); err != nil {
			return err
		}
		fmt.Printf("copy written to %s\n", subjectOutPath)
	}

	if !res.Complete() {
		return nil
	}
	if err := req.Action(hash, time.Now().UTC()); err != nil {
		return err
	}
	if err := repo.SaveRequest(ctx, *req); err != nil {
		return err
	}
	fmt.Printf("request %s actioned\n", req.ID)
	return nil
}

// openErasureDeps wires the repository and resolves the containment root.
// erasureDeps is everything the erasure path needs from the environment.
type erasureDeps struct {
	Repo *postgres.DataSubjectRepository
	DB   *sql.DB
	// Audit records who ran the erasure (GitHub #961, GDPR design §4.29).
	Audit persistence.AdminAuditRepository
	// Cfg is the loaded daemon config, kept so the redaction path can build its
	// rewrite client from the same chat settings the daemon uses.
	Cfg  *config.Config
	Root string
}

func openErasureDeps(ctx context.Context) (*erasureDeps, func(), error) {
	cfg, _, err := config.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("load config: %w", err)
	}
	backend, err := storage.Open(ctx, cfg.Database)
	if err != nil {
		return nil, nil, fmt.Errorf("open database: %w", err)
	}
	closeFn := func() { _ = backend.Close() }
	db, err := requirePostgresSubjectVerb(backend, "subject erase",
		"Art 17 erasure (the artifact cascade, chunk redaction with re-embed, the derived-graph "+
			"repositories and the schema's ON DELETE cascades)")
	if err != nil {
		closeFn()
		return nil, nil, err
	}
	root := cfg.Storage.ArtifactsPath
	if strings.TrimSpace(root) == "" {
		// Without a containment root there is no boundary for the recursive
		// deletes the cascade performs. Refuse rather than guess.
		closeFn()
		return nil, nil, fmt.Errorf(
			"storage.artifacts_path is not configured; refusing to erase files without a containment root")
	}
	return &erasureDeps{
		Repo:  postgres.NewDataSubjectRepository(db),
		DB:    db,
		Audit: postgres.NewAdminAuditRepository(db),
		Root:  root,
		Cfg:   cfg,
	}, closeFn, nil
}

// newSubjectExecutor composes the row deleter with the full artifact cascade.
//
// Artifacts go through erasure.EraseIncludingArtifact, not a row delete: the
// cascade also removes the extraction rows, the derived memory chunks, the
// extraction storage directories, and the uploaded file itself. A plain row
// delete would orphan every one of those while reporting success.
func newSubjectExecutor(d *erasureDeps, requestID string) (*datasubject.Executor, error) {
	redact, rewriter, err := newRedactDeps(d.Cfg, d)
	if err != nil {
		// Configured but broken. Refuse rather than degrade every shared record to a
		// deferral, which would read as a policy decision instead of a fault.
		return nil, fmt.Errorf("wire redaction capability: %w", err)
	}
	if !rewriter {
		fmt.Println("\nNOTE: no rewrite model is configured (chat.endpoint + chat.model, or " +
			"--rewrite-model), so memory records shared with other people will be DEFERRED " +
			"rather than redacted. They are listed in the report and stay un-erased. Shared " +
			"conversation transcripts need no model and are handled.")
	}
	return &datasubject.Executor{
		Redact: redact,
		Rows:   d.Repo,
		// Channel sessions are erased through the fence (slice 5d-2, art17
		// redact design §15.18), and Telegram's named saves with them.
		Sessions:      d.Repo.ChannelSessionEraser(),
		TelegramSaves: telegramSavesFor(d.Cfg),
		Artifacts: cascadeEraser{svc: &erasure.Service{
			Docs:      postgres.NewExtractedDocumentRepository(d.DB),
			Chunks:    memory.NewRepository(d.DB),
			Artifacts: artifactRowStore{repo: postgres.NewArtifactRepository(d.DB)},
			// Derived is what makes this an Art 17 erasure rather than retention
			// pruning: entities and edges built from the erased chunks are hard
			// DELETED, and the quarantined pre-ingest copy of the text goes with
			// them. RequestID authorises those deletes and appears in no other
			// path (design §4.14).
			Derived:      postgres.NewErasureDerivedRepository(d.DB),
			RequestID:    requestID,
			ArtifactRoot: d.Root,
		}},
	}, nil
}

// buildErasurePlan collects the subject's links and decides their treatment.
func buildErasurePlan(
	ctx context.Context, repo *postgres.DataSubjectRepository, req datasubject.Request,
) (*datasubject.ErasurePlan, error) {
	links, err := repo.ListLinks(ctx, req.SubjectID)
	if err != nil {
		return nil, err
	}
	items, err := repo.CollectItems(ctx, req.SubjectID, links)
	if err != nil {
		return nil, err
	}
	methods := map[string]bool{}
	for _, l := range links {
		methods[string(l.Source)] = true
	}
	methodList := make([]string, 0, len(methods))
	for m := range methods {
		methodList = append(methodList, m)
	}
	sort.Strings(methodList)
	plan, err := datasubject.PlanErasure(req, items, methodList)
	if err != nil {
		return nil, err
	}
	// Before execution: erasing a row removes the links the reach is traced
	// through (GDPR design §4.24).
	reach, err := repo.Reach(ctx, req.SubjectID)
	if err != nil {
		return nil, fmt.Errorf("recipients the subject's rows reached: %w", err)
	}
	plan.ReceivedBy = &reach
	return plan, nil
}

// telegramSavesFor locates the Telegram bot's named saves from the same
// config the daemon reads (§15.18.1); nil when the bot keeps no files.
func telegramSavesFor(cfg *config.Config) *datasubject.TelegramSaves {
	if cfg == nil || strings.TrimSpace(cfg.Telegram.SessionPath) == "" {
		return nil
	}
	return &datasubject.TelegramSaves{Root: filepath.Dir(cfg.Telegram.SessionPath)}
}

// assessResidual records the operator's per-request assessment of the
// residual (#346 Q2, art17 redact design §15.19): what remains of the subject
// inside other participants' messages after a shared transcript is redacted
// is kept only on a ground assessed for this request, never automatically.
// The ground is the deployer's own; the error suggests the EU one.
func assessResidual(plan *datasubject.ErasurePlan, text, by string, now time.Time) error {
	if !plan.MayLeaveResidual() {
		return nil
	}
	text, by = strings.TrimSpace(text), strings.TrimSpace(by)
	if text == "" || by == "" {
		return fmt.Errorf("this erasure redacts shared conversations, so what remains of the subject in other " +
			"people's messages (quotes, context) is kept only on a ground you assess for this request.\n" +
			"Pass --residual-assessment \"<ground and reasoning>\" and --assessed-by <who>, for example:\n" +
			"  --residual-assessment \"GDPR Art 17(3)(a): the other participants' freedom of expression in their " +
			"own recorded speech; the subject's own messages removed and identifiers masked\" --assessed-by <you>\n" +
			"Add your national basis where one applies. Both are recorded in the request report")
	}
	plan.ResidualAssessment = &datasubject.ResidualAssessment{Text: text, By: by, At: now}
	return nil
}

// unlinkableLister is the audit-table listing an erasure reads (GitHub #990).
type unlinkableLister interface {
	FindUnlinkableMentions(ctx context.Context, term, projectID string, limit int) ([]persistence.UnlinkableMention, error)
}

// erasureResidualLimit bounds each term's listing per table.
const erasureResidualLimit = 500

// listErasureResiduals lists, across every project, the recall queries and
// autonomy decisions whose text contains one of the subject's terms (GDPR
// design §4.28.2 item 4), de-duplicated, in the order found. A failed listing
// is an error, never an empty list.
func listErasureResiduals(ctx context.Context, src unlinkableLister, terms []string) ([]datasubject.UnlinkableResidual, bool, error) {
	seen := map[string]bool{}
	var out []datasubject.UnlinkableResidual
	truncated := false
	for _, term := range terms {
		got, err := src.FindUnlinkableMentions(ctx, term, "", erasureResidualLimit)
		if err != nil {
			return nil, false, err
		}
		// The limit is per table: a table that filled it may hold more
		// (review a8d6 F3). Row ids are each table's primary key, so table
		// and id identify a row across projects.
		perTable := map[string]int{}
		for _, m := range got {
			perTable[m.Table]++
		}
		for _, n := range perTable {
			if n >= erasureResidualLimit {
				truncated = true
			}
		}
		for _, m := range got {
			if key := m.Table + ":" + m.RowID; !seen[key] {
				seen[key] = true
				out = append(out, datasubject.UnlinkableResidual{Table: m.Table, RowID: m.RowID, ProjectID: m.ProjectID})
			}
		}
	}
	return out, truncated, nil
}

// attachErasureResiduals names, in the result, the recall queries and
// autonomy decisions that mention the subject (GitHub #990, GDPR design
// §4.28.2 item 4), searched for the subject's display name and identifier
// values across every project. A failed listing does not undo the erasure;
// the report then says the logs were not searched, so a failure never reads
// as "no residuals".
func attachErasureResiduals(ctx context.Context, deps *erasureDeps, req datasubject.Request, plan *datasubject.ErasurePlan, res *datasubject.ErasureResult) {
	notSearched := func(err error) {
		fmt.Fprintf(os.Stderr, "warning: the recall-query and autonomy-decision listing failed: %v\n", err)
		plan.Limitations = append(plan.Limitations, LimitationResidualsNotSearched)
	}
	// A failed lookup of the search terms is a failed listing too, never "no
	// residuals" (review a8d6 F1).
	subj, err := deps.Repo.GetSubject(ctx, req.SubjectID)
	if err != nil {
		notSearched(err)
		return
	}
	ids, err := deps.Repo.ListIdentifiers(ctx, req.SubjectID)
	if err != nil {
		notSearched(err)
		return
	}
	names := []string{subj.DisplayName}
	for _, id := range ids {
		names = append(names, id.Value)
	}
	residuals, truncated, err := listErasureResiduals(ctx, persistence.NewSQLSubjectTextSearch(deps.DB), subjectresolve.SearchTerms("", names))
	if err != nil {
		notSearched(err)
		return
	}
	if truncated {
		plan.Limitations = append(plan.Limitations, LimitationResidualsTruncated)
	}
	res.UnlinkableResiduals = residuals
	if len(residuals) > 0 {
		fmt.Printf("\n%d internal log entr(ies) mention the subject but cannot be linked: they remain until the "+
			"retention purge (at least 180 days after each was written) or until removed by hand:\n", len(residuals))
		for _, r := range residuals {
			fmt.Printf("  %-24s %s (project %s)\n", r.Table, r.RowID, r.ProjectID)
		}
	}
}

// LimitationResidualsTruncated is the report's line when a listing filled its
// limit, so more log entries may mention the subject than are listed.
const LimitationResidualsTruncated = "More internal log entries may mention you than are listed; " +
	"an operator will check the rest."

// LimitationResidualsNotSearched is the report's line when the internal logs
// could not be searched for the subject (GitHub #990).
const LimitationResidualsNotSearched = "The internal logs (search queries and automated decisions) " +
	"could not be searched for your name during this erasure; an operator will check them."
