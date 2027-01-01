package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/subjectstore"
	"vornik.io/vornik/internal/storage"
)

var (
	subjectName          string
	subjectIDKind        string
	subjectIDValue       string
	subjectRequestKind   string
	subjectReceivedAt    string
	subjectVerifiedBy    string
	subjectVerifiedHow   string
	subjectRefuseWhy     string
	subjectOutPath       string
	subjectEraseApply    bool
	subjectRewriteModel  string
	subjectLinkTable     string
	subjectLinkRow       string
	subjectLinkProject   string
	subjectLinkShared    bool
	subjectErasureGround string
	subjectEraseYes      bool
	// subjectResidualAssessment and subjectAssessedBy record the per-request
	// assessment of the residual (#346 Q2).
	subjectResidualAssessment string
	subjectAssessedBy         string
)

var subjectCmd = &cobra.Command{
	Use:   "subject",
	Short: "GDPR data-subject rights (access, and the request ledger)",
	Long: `Exercise and record GDPR data-subject rights.

A data subject is a person this deployment holds data about. The subject axis
records WHICH person a row of personal data concerns, which is what makes
Articles 15, 16, 17 and 20 answerable per-person rather than by hand-searching
free text.

Identity verification is a hard gate, not a formality: producing an access
export for an unverified requester discloses that person's data to whoever
asked, so the request mechanism is itself an attack surface. Nothing can be
exported until 'subject verify' has recorded who established identity and how.`,
}

var subjectCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Register a data subject",
	Args:  cobra.NoArgs,
	RunE:  runSubjectCreate,
}

var subjectIdentifyCmd = &cobra.Command{
	Use:   "identify <subject-id>",
	Short: "Record an identifier for a subject (operator-asserted)",
	Long: `Record something that identifies this subject: an account, a key, a chat
identity, an email address, or a name other people use for them (--kind name).

A request finds the subject's chats, tasks and messages by what is recorded here and by
the sign-ins of their account. Nothing is recorded automatically when they write,
so record each identity they use without having signed in to an account:

  --kind user_id    the account id
  --kind api_key    the key id
  --kind channel    <channel>:<id>, such as telegram:<number>, slack:<user id>
                    or github:<login>
  --kind email      the address they write to the assistant from
  --kind web_chat   the session id of a web chat that is theirs

An erasure removes the recorded identifiers and the subject's --name label from
records it keeps for other people. A subject made by a person's own memory note
has their account id as its label: record their name with --kind name.

Recorded with source 'operator_asserted': you are asserting the link, so it is
trusted but attributable rather than derived.`,
	Args: cobra.ExactArgs(1),
	RunE: runSubjectIdentify,
}

var subjectLinkCmd = &cobra.Command{
	Use:   "link <subject-id>",
	Short: "Record that a subject appears in a specific row",
	Long: `Link a subject to a row of personal data.

--table must name one of the tables the export and erasure executors know how
to act on; anything else is refused rather than stored, so a link can never
point somewhere nothing can read.

--shared marks a row that ALSO concerns other people. Its content is then
withheld from an access export under Article 15(4). If you are unsure, pass
--shared: the unknown case is treated as shared, because guessing the other way
discloses one person's data to another.`,
	Args: cobra.ExactArgs(1),
	RunE: runSubjectLink,
}

var subjectRequestCmd = &cobra.Command{
	Use:   "request <subject-id>",
	Short: "Open a rights request and start the Article 12(3) clock",
	Args:  cobra.ExactArgs(1),
	RunE:  runSubjectRequest,
}

var subjectVerifyCmd = &cobra.Command{
	Use:   "verify <request-id>",
	Short: "Record that the requester's identity is established",
	Long: `Clear the identity gate for a request.

Both --by and --how are required. An unattributable verification is
indistinguishable from none, and the question after an incident is who let a
request through and on what evidence.

If you cannot identify the requester, do NOT verify — refuse the request with
'subject refuse', citing Article 12(6). That is the lawful answer, and it is a
response the subject can challenge rather than silence.`,
	Args: cobra.ExactArgs(1),
	RunE: runSubjectVerify,
}

var subjectRefuseCmd = &cobra.Command{
	Use:   "refuse <request-id>",
	Short: "Refuse a request, with a stated ground",
	Args:  cobra.ExactArgs(1),
	RunE:  runSubjectRefuse,
}

var subjectExportCmd = &cobra.Command{
	Use:   "export <request-id>",
	Short: "Produce the Article 15 / 20 report for a verified request",
	Long: `Assemble the report for a verified access or portability request.

Records that also concern other people are LISTED but their content is withheld
under Article 15(4) — handing over a record naming three people because one of
them asked would trade one obligation for two breaches.

The report states the limits of its own search. It covers everything the
deployment could identify as being about the subject; it is not a guarantee that
no further data exists, and the subject is entitled to know that.`,
	Args: cobra.ExactArgs(1),
	RunE: runSubjectExport,
}

var subjectRequestsCmd = &cobra.Command{
	Use:   "requests",
	Short: "List live requests with their Article 12(3) deadlines",
	Args:  cobra.NoArgs,
	RunE:  runSubjectRequests,
}

func init() {
	subjectCreateCmd.Flags().StringVar(&subjectName, "name", "", "the person's name (required); an erasure removes it from records kept for other people")
	subjectIdentifyCmd.Flags().StringVar(&subjectIDKind, "kind", "", "identifier kind: email | channel | user_id | operator_id | name | web_chat (required)")
	subjectIdentifyCmd.Flags().StringVar(&subjectIDValue, "value", "", "identifier value (required)")
	subjectRequestCmd.Flags().StringVar(&subjectRequestKind, "kind", "access", "access | portability | erasure | rectification | restriction | objection")
	subjectRequestCmd.Flags().StringVar(&subjectReceivedAt, "received-at", "",
		"when the request was received, RFC 3339 or YYYY-MM-DD (00:00 UTC); the Art 12(3) month runs from receipt (default: now)")
	subjectVerifyCmd.Flags().StringVar(&subjectVerifiedBy, "by", "", "who established identity (required)")
	subjectVerifyCmd.Flags().StringVar(&subjectVerifiedHow, "how", "", "how identity was established (required)")
	subjectRefuseCmd.Flags().StringVar(&subjectRefuseWhy, "reason", "", "the ground for refusal (required)")
	subjectExportCmd.Flags().StringVar(&subjectOutPath, "out", "", "write the report here instead of stdout")
	subjectRequestCmd.Flags().StringVar(&subjectErasureGround, "ground", "",
		"Art 17(1) ground, required for --kind erasure (see 'subject erase --help')")
	subjectEraseCmd.Flags().StringVar(&subjectOutPath, "out", "", "write the erasure report here instead of stdout")
	subjectEraseCmd.Flags().BoolVar(&subjectEraseApply, "apply", false,
		"skip per-record review of proposed redactions (AUDITED: every record committed "+
			"this way is stamped review_bypassed in the request record)")
	subjectEraseCmd.Flags().StringVar(&subjectRewriteModel, "rewrite-model", "",
		"model used to rewrite shared records (defaults to the chat section's model)")
	subjectEraseCmd.Flags().BoolVar(&subjectEraseYes, "yes", false,
		"skip the confirmation prompt (erasure is irreversible)")
	subjectEraseCmd.Flags().StringVar(&subjectResidualAssessment, "residual-assessment", "",
		"the ground and reasoning for keeping what remains of the subject in other people's messages, "+
			"assessed for this request (required when shared conversations are redacted)")
	subjectEraseCmd.Flags().StringVar(&subjectAssessedBy, "assessed-by", "",
		"who made the residual assessment (required with --residual-assessment)")
	subjectLinkCmd.Flags().StringVar(&subjectLinkTable, "table", "", "table the row lives in (required)")
	subjectLinkCmd.Flags().StringVar(&subjectLinkRow, "row", "", "row id (required; channel_sessions: <kind>/<session_id>)")
	subjectLinkCmd.Flags().StringVar(&subjectLinkProject, "project", "", "project id, for project-scoped tables")
	subjectLinkCmd.Flags().BoolVar(&subjectLinkShared, "shared", false,
		"the row also concerns other people (an access report lists it without its content)")

	subjectCmd.AddCommand(subjectCreateCmd, subjectIdentifyCmd, subjectLinkCmd, subjectRequestCmd,
		subjectVerifyCmd, subjectRefuseCmd, subjectExportCmd, subjectEraseCmd, subjectRequestsCmd)
	rootCmd.AddCommand(subjectCmd)
}

// openSubjectRepo wires the repository on either driver (GitHub #355), or
// explains why it cannot.
// openSubjectRepo opens the subject store and the admin_audit store every
// verb records itself in (GitHub #961, GDPR design §4.29). A variable so a
// test can hand a verb its own stores.
var openSubjectRepo = func(ctx context.Context) (*subjectstore.Repository, persistence.AdminAuditRepository, func(), error) {
	cfg, _, err := loadConfig()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load config: %w", err)
	}
	backend, err := openDatabase(ctx, cfg.Database)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open database: %w", err)
	}
	repo, err := subjectStoreFor(backend, "subject")
	if err != nil {
		_ = backend.Close()
		return nil, nil, nil, err
	}
	return repo, backendAudit(backend), func() { _ = backend.Close() }, nil
}

// backendAudit is the backend's admin_audit store, nil when it has none
// (auditSubjectVerb then refuses rather than skipping).
func backendAudit(backend *storage.Backend) persistence.AdminAuditRepository {
	if backend == nil || backend.Repos == nil {
		return nil
	}
	return backend.Repos.AdminAudit
}

func runSubjectCreate(_ *cobra.Command, _ []string) error {
	if strings.TrimSpace(subjectName) == "" {
		return fmt.Errorf("--name is required")
	}
	_ = checkSearchable("label", subjectName) // prints it; a label may be a case number
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, audit, closeFn, err := openSubjectRepo(ctx)
	if err != nil {
		return err
	}
	defer closeFn()

	s := datasubject.Subject{ID: newSubjectID(), DisplayName: subjectName}
	if err := repo.CreateSubject(ctx, s); err != nil {
		return err
	}
	if err := auditSubjectChange(ctx, audit, "create", s.ID, nil); err != nil {
		return err
	}
	fmt.Printf("data subject registered: %s (%s)\n", s.ID, s.DisplayName)
	fmt.Printf("next: vornikctl subject identify %s --kind email --value someone@example.com\n", s.ID)
	return nil
}

// checkSearchable refuses a name that is in everybody's texts, and says of an
// id of that kind what it is not used for (GitHub #1521).
func checkSearchable(kind, value string) error {
	switch {
	case datasubject.Searchable(value):
		return nil
	case kind == "name":
		return fmt.Errorf("%q is too short to find a person by: it stands in other people's texts. Enter the full name", value)
	}
	fmt.Printf("note: %q finds the records stored under it, but it is too short to search texts by\n", value)
	return nil
}

func runSubjectIdentify(_ *cobra.Command, args []string) error {
	if strings.TrimSpace(subjectIDKind) == "" || strings.TrimSpace(subjectIDValue) == "" {
		return fmt.Errorf("--kind and --value are required")
	}
	value := subjectIDValue
	if subjectIDKind == datasubject.KindEmail {
		norm, err := datasubject.NormaliseEmail(value)
		if err != nil {
			return err
		}
		value = norm
	}
	if err := checkSearchable(subjectIDKind, value); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, audit, closeFn, err := openSubjectRepo(ctx)
	if err != nil {
		return err
	}
	defer closeFn()

	// An identifier already claimed by a different subject is a merge, and a
	// wrong merge discloses one person's data to another — refuse and let a
	// human decide.
	if existing, err := repo.FindSubjectByIdentifier(ctx, subjectIDKind, value); err != nil {
		return err
	} else if existing != "" && existing != args[0] {
		return fmt.Errorf("identifier %s=%s already belongs to subject %s; "+
			"merging two subjects would disclose one person's data to another — resolve this deliberately",
			subjectIDKind, value, existing)
	}

	id := datasubject.Identifier{
		Kind: subjectIDKind, Value: value,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain,
	}
	if err := repo.AddIdentifier(ctx, args[0], id); err != nil {
		return err
	}
	// The kind, never the value (GDPR design §4.29).
	if err := auditSubjectChange(ctx, audit, "identify", args[0], map[string]any{"kind": id.Kind}); err != nil {
		return err
	}
	fmt.Printf("identifier recorded: %s=%s (source=operator_asserted)\n", id.Kind, id.Value)
	return nil
}

func runSubjectLink(_ *cobra.Command, args []string) error {
	if strings.TrimSpace(subjectLinkTable) == "" || strings.TrimSpace(subjectLinkRow) == "" {
		return fmt.Errorf("--table and --row are required")
	}
	excl := datasubject.ExclusiveRow
	if subjectLinkShared {
		excl = datasubject.SharedRow
	}
	link := datasubject.Link{
		Table: datasubject.LinkableTable(subjectLinkTable), RowID: subjectLinkRow,
		ProjectID:  subjectLinkProject,
		Source:     datasubject.SourceOperatorAsserted,
		Confidence: datasubject.ConfidenceCertain,
		// An operator asserting a link may still be unsure whether the row
		// concerns others; --shared is how they say so, and Validate refuses a
		// table outside the closed set before anything is stored.
		Exclusivity: excl,
	}
	if err := link.Validate(); err != nil {
		return fmt.Errorf("%w\n\nlinkable tables: %s", err, strings.Join(datasubject.LinkableTables(), ", "))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, audit, closeFn, err := openSubjectRepo(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := repo.AddLink(ctx, args[0], link); err != nil {
		return err
	}
	if err := auditSubjectChange(ctx, audit, "link", args[0], map[string]any{
		"table": string(link.Table), "row": link.RowID, "exclusivity": string(link.Exclusivity)}); err != nil {
		return err
	}
	fmt.Printf("linked %s row %s to subject %s (%s)\n", link.Table, link.RowID, args[0], link.Exclusivity)
	if link.Table == datasubject.TableChannelSessions {
		owner, err := repo.SessionOwner(ctx, args[0], link.RowID)
		if err != nil {
			return fmt.Errorf("the link was made; whose conversation it is could not be read: %w", err)
		}
		if s := owner.ForOperator(); s != "" {
			fmt.Println(s)
		}
	}
	return nil
}

func runSubjectRequest(_ *cobra.Command, args []string) error {
	kind := datasubject.RequestKind(subjectRequestKind)
	switch kind {
	case datasubject.RequestAccess, datasubject.RequestPortability, datasubject.RequestErasure,
		datasubject.RequestRectification, datasubject.RequestRestriction, datasubject.RequestObjection:
	default:
		return fmt.Errorf("unknown request kind %q", subjectRequestKind)
	}
	// The Art 17 ground is captured HERE, at intake, because it is a fact about
	// what the subject asked for — and because it decides whether a record that
	// also concerns somebody else is redacted or destroyed. Choosing it later, at
	// execution time, would turn a statutory limb into an operator preference.
	ground := datasubject.ErasureGround(subjectErasureGround)
	if kind == datasubject.RequestErasure {
		if err := ground.Validate(); err != nil {
			return fmt.Errorf("%w\n\nPass --ground with one of:\n%s", err, erasureGroundHelp())
		}
	} else if strings.TrimSpace(subjectErasureGround) != "" {
		return fmt.Errorf("--ground applies only to an erasure request, not %q", kind)
	}
	received, err := receivedAt(subjectReceivedAt, time.Now().UTC())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, audit, closeFn, err := openSubjectRepo(ctx)
	if err != nil {
		return err
	}
	defer closeFn()

	req := datasubject.Request{
		ID: newRequestID(), SubjectID: args[0], Kind: kind,
		State: datasubject.StateOpen, OpenedAt: received,
		ErasureGround: ground,
	}
	if err := repo.CreateRequest(ctx, req); err != nil {
		return err
	}
	if err := auditSubjectChange(ctx, audit, "request", req.ID, map[string]any{"subject": req.SubjectID, "kind": string(req.Kind)}); err != nil {
		return err
	}
	fmt.Printf("request opened: %s (%s) for subject %s\n", req.ID, req.Kind, req.SubjectID)
	fmt.Printf("Article 12(3) response due: %s\n", req.Deadline().Format(time.RFC3339))
	fmt.Printf("next: establish identity, then\n  vornikctl subject verify %s --by <you> --how <evidence>\n", req.ID)
	return nil
}

// receivedAt is when the request was received (--received-at), defaulting to
// now; the Art 12(3) clock runs from receipt, so a request logged late must
// not get a later deadline (#590, GDPR rights design §4.20.6).
func receivedAt(flag string, now time.Time) (time.Time, error) {
	if strings.TrimSpace(flag) == "" {
		return now, nil
	}
	t, err := parseFlagTime("--received-at", flag)
	if err != nil {
		return time.Time{}, err
	}
	if t.After(now) {
		return time.Time{}, fmt.Errorf("--received-at %s is in the future", t.Format(time.RFC3339))
	}
	return t, nil
}

func runSubjectVerify(_ *cobra.Command, args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, audit, closeFn, err := openSubjectRepo(ctx)
	if err != nil {
		return err
	}
	defer closeFn()

	req, err := repo.GetRequest(ctx, args[0])
	if err != nil {
		return err
	}
	if err := req.Verify(subjectVerifiedBy, subjectVerifiedHow, time.Now().UTC()); err != nil {
		return err
	}
	if err := repo.SaveRequest(ctx, req); err != nil {
		return err
	}
	if err := auditSubjectChange(ctx, audit, "verify", req.ID, nil); err != nil {
		return err
	}
	fmt.Printf("request %s verified by %q (%s)\n", req.ID, req.VerifiedBy, req.VerifiedHow)
	return nil
}

func runSubjectRefuse(_ *cobra.Command, args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, audit, closeFn, err := openSubjectRepo(ctx)
	if err != nil {
		return err
	}
	defer closeFn()

	req, err := repo.GetRequest(ctx, args[0])
	if err != nil {
		return err
	}
	if err := req.Refuse(subjectRefuseWhy); err != nil {
		return err
	}
	if err := repo.SaveRequest(ctx, req); err != nil {
		return err
	}
	if err := auditSubjectChange(ctx, audit, "refuse", req.ID, nil); err != nil {
		return err
	}
	fmt.Printf("request %s refused: %s\n", req.ID, req.RefusedReason)
	fmt.Println("Tell the subject this ground — Article 12(4) requires it, and an unexplained refusal reads as obstruction.")
	return nil
}

func runSubjectExport(_ *cobra.Command, args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	repo, audit, closeFn, err := openSubjectRepo(ctx)
	if err != nil {
		return err
	}
	defer closeFn()

	req, err := repo.GetRequest(ctx, args[0])
	if err != nil {
		return err
	}
	// The report states recipients and retention windows from the
	// configuration (Art 15(1)(c), (d); GDPR design §4.22, #470).
	cfg := loadExportConfig(loadConfig, os.Stderr)
	exp, ids, blob, hash, err := assembleSubjectExport(ctx, repo, req, cfg)
	if err != nil {
		return err
	}
	// GitHub #961: recorded before anything is printed or written, and
	// refused when it cannot be: a disclosure with no record is the gap.
	if err := auditSubjectVerb(ctx, audit, "export", req.ID, map[string]any{
		"items": len(exp.Items), "withheld": countWithheld(exp), "report_hash": hash}); err != nil {
		return fmt.Errorf("export not written: %w", err)
	}

	if subjectOutPath != "" {
		if err := os.WriteFile(subjectOutPath, blob, 0o600); err != nil {
			// The disclosure was recorded but did not happen: say so in the
			// trail too (review 32d6 F3).
			if aerr := auditSubjectChange(ctx, audit, "export-undelivered", req.ID, map[string]any{"report_hash": hash}); aerr != nil {
				return errors.Join(err, aerr)
			}
			return err
		}
		fmt.Printf("report written to %s\n", subjectOutPath)
	} else {
		fmt.Println(string(blob))
	}

	if err := req.Action(hash, time.Now().UTC()); err != nil {
		return err
	}
	if err := repo.SaveRequest(ctx, req); err != nil {
		return err
	}
	fmt.Printf("\nrequest %s actioned; report hash %s\n", req.ID, hash)
	fmt.Printf("%d item(s); %d listed without content because they also concern other people: decide on each and tell the person (Art 15(4), Art 12(4))\n", len(exp.Items), countWithheld(exp))
	warnIfKGUnresolved(ids, req)
	return nil
}

// loadExportConfig loads the configuration for the report's recipients and
// retention windows, best effort: a failure must not block the right of
// access, so it is reported to w and nil is returned, which the report states
// as unknown (review 6a1e, GDPR design §4.22).
func loadExportConfig(load func() (*config.Config, string, error), w io.Writer) *config.Config {
	cfg, _, err := load()
	if err != nil {
		_, _ = fmt.Fprintf(w, "warning: config not read (%v); the report states recipients and retention as unknown\n", err)
		return nil
	}
	return cfg
}

// assembleSubjectExport builds the Art 15 / Art 20 report for a request and
// returns it with the subject's identifiers, the serialised artefact and its
// hash. It writes nothing: the caller emits the artefact and actions the
// request. Split from runSubjectExport so the artefact the subject receives is
// testable on a real store (GDPR design §4.20, #115).
//
// cfg supplies the recipients and retention windows (§4.22, #470); nil leaves
// them stated as unknown, never empty.
func assembleSubjectExport(ctx context.Context, repo *subjectstore.Repository, req datasubject.Request, cfg *config.Config) (
	exp *datasubject.Export, ids []datasubject.Identifier, blob []byte, hash string, err error) {
	links, err := repo.LinksWithAuthored(ctx, req.SubjectID, datasubject.ExclusiveRow)
	if err != nil {
		return nil, nil, nil, "", err
	}
	items, err := repo.CollectItems(ctx, req.SubjectID, links)
	if err != nil {
		return nil, nil, nil, "", err
	}
	own, err := repo.PersonRecordItems(ctx, req.SubjectID)
	if err != nil {
		return nil, nil, nil, "", err
	}
	items = append(items, own...)
	methods := map[string]bool{}
	for _, l := range links {
		methods[string(l.Source)] = true
	}
	methodList := make([]string, 0, len(methods))
	for m := range methods {
		methodList = append(methodList, m)
	}

	exp, err = datasubject.BuildExport(req, items, methodList)
	if err != nil {
		return nil, nil, nil, "", err
	}
	noAuthor, nameOnly, err := repo.UnattributedMessages(ctx, req.SubjectID)
	if err != nil {
		return nil, nil, nil, "", err
	}
	exp.Limitations = append(exp.Limitations, datasubject.UnattributedMessages(noAuthor, nameOnly)...)
	noWriter, modelCalls, err := repo.UnattributedTurns(ctx, req.SubjectID)
	if err != nil {
		return nil, nil, nil, "", err
	}
	exp.Limitations = append(exp.Limitations, datasubject.UnattributedTurns(noWriter, modelCalls)...)
	ids, err = repo.ListIdentifiers(ctx, req.SubjectID)
	if err != nil {
		return nil, nil, nil, "", err
	}
	exp.SetIdentifiers(ids)
	// Who received calls built from the subject's rows (GDPR design §4.24),
	// beside the configured recipients below.
	reach, err := repo.Reach(ctx, req.SubjectID)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("recipients the subject's rows reached: %w", err)
	}
	exp.SetReach(reach)
	if cfg != nil {
		var chats []string
		for _, l := range links {
			if l.Table == datasubject.TableChannelSessions {
				chats = append(chats, l.RowID)
			}
		}
		exp.Limitations = append(exp.Limitations, telegramSavesFor(cfg).Notes(chats)...)
		exp.SetRecipients(subjectRecipients(cfg))
		exp.SetRetention(subjectRetention(cfg))
	}

	// Belt: assert the Art 15(4) property on the finished artefact before it
	// leaves the process. The leak is silent and the report looks plausible
	// either way, so it is checked rather than assumed.
	if exp.LeaksForeignContent(items) {
		return nil, nil, nil, "", fmt.Errorf("refusing to emit the report: it would disclose content from a record " +
			"that also concerns another person (Art 15(4)) — this is a bug, please report it")
	}

	blob, err = json.MarshalIndent(exp, "", "  ")
	if err != nil {
		return nil, nil, nil, "", err
	}
	sum := sha256.Sum256(blob)
	return exp, ids, blob, "sha256:" + hex.EncodeToString(sum[:]), nil
}

// warnIfKGUnresolved tells the operator when a request has been served without
// the knowledge-graph binder ever having been resolved for this subject.
//
// Increment 4 is resolve-on-demand by controller decision, which means it does
// not run unless someone runs it — so the failure mode is a report that is
// narrower than it could have been, produced without anyone noticing. The
// subject-facing artefact already states the coverage limit; this line is for
// the operator, who is the only one who can still do something about it.
//
// Printed AFTER the report rather than as a gate: refusing to export because an
// optional widening step was skipped would put the Art 12(3) clock at risk over
// a judgement that is the operator's to make.
//
// resolve-kg needs a VERIFIED request (design §4.17.9): while this one still
// is, the hint names it; once it has been actioned (an export), a widening run
// needs a fresh verified request, and the hint says so rather than printing a
// command that would be refused.
func warnIfKGUnresolved(ids []datasubject.Identifier, req datasubject.Request) {
	for _, id := range ids {
		if id.Kind == datasubject.KindKGEntity {
			return
		}
	}
	fmt.Printf("\nNOTE: no knowledge-graph entity is bound to this subject, so records that name\n")
	fmt.Printf("them only in prose were not covered. If they may be NAMED in ingested content:\n\n")
	if req.MayProduceData() {
		fmt.Printf("  vornikctl subject resolve-kg %s --request %s\n\n", req.SubjectID, req.ID)
	} else {
		fmt.Printf("  vornikctl subject resolve-kg %s --request <a verified request for this subject>\n\n", req.SubjectID)
		fmt.Printf("Request %s is %s; resolution runs only under a verified request.\n", req.ID, req.State)
	}
	fmt.Printf("It previews candidates and writes nothing until you name one.\n")
}

func countWithheld(e *datasubject.Export) int {
	n := 0
	for _, it := range e.Items {
		if it.Withheld != "" {
			n++
		}
	}
	return n
}

func runSubjectRequests(_ *cobra.Command, _ []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, _, closeFn, err := openSubjectRepo(ctx) // lists ids and states only: not audited (§4.29)
	if err != nil {
		return err
	}
	defer closeFn()

	reqs, err := repo.ListLiveRequests(ctx)
	if err != nil {
		return err
	}
	if len(reqs) == 0 {
		fmt.Println("no live rights requests.")
		return nil
	}
	now := time.Now().UTC()
	fmt.Printf("%-28s %-14s %-10s %-22s %s\n", "REQUEST", "KIND", "STATE", "DUE (Art 12(3))", "STATUS")
	for _, r := range reqs {
		status := "in time"
		switch {
		case r.Overdue(now):
			status = "OVERDUE — the response deadline has passed"
		case r.NeedsAttention(now):
			status = "DUE SOON — act now"
		}
		fmt.Printf("%-28s %-14s %-10s %-22s %s\n",
			r.ID, r.Kind, r.State, r.Deadline().Format(time.RFC3339), status)
	}
	return nil
}

func newSubjectID() string { return "ds_" + time.Now().UTC().Format("20060102150405.000000") }
func newRequestID() string { return "dsr_" + time.Now().UTC().Format("20060102150405.000000") }
