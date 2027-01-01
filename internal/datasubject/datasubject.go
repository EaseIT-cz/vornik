// Package datasubject models the GDPR data-subject axis: who a row of personal
// data is about, how we came to believe that, and how confident we are.
//
// WHY THIS EXISTS. Nothing in the schema said which person a row concerned, so
// four rights were unexercisable per-person (Art 15 access, 16 rectification,
// 17 erasure, 20 portability). Deletion existed at project grain and at chunk
// grain, and neither answers "erase everything you hold about this person" — to
// honour an Art 17 request an operator had to hand-grep free text across six
// tables and hope. That is not a right being honoured; it is a search being
// performed.
//
// WHY LINKS AND NOT A COLUMN. A `data_subject_id` column on each
// personal-data-bearing table would assert that every row concerns exactly one
// person. That is false for the rows that matter most: a chat turn or a memory
// chunk routinely concerns several. A column also leaves nowhere to record
// provenance, and forces a migration on every table. Links model the real
// many-to-many, carry their own evidence, and can be rebuilt from scratch when
// a binder improves.
//
// THE HONESTY REQUIREMENT. Every link records its Source and Confidence,
// because a link derived from an LLM's entity extraction is not the same kind
// of fact as one derived from an authenticated session. An erasure or access
// report that presented them identically would overstate what the deployment
// actually knows, and overstating is the specific failure this design set out
// to avoid.
//
// see LLD § https://docs.vornik.io
package datasubject

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Source records HOW a link or identifier came to be believed. Ordered from
// most to least trustworthy.
type Source string

const (
	// SourceAuthenticated — the subject proved control of the identity
	// (an authenticated session, or a channel round-trip). No inference.
	SourceAuthenticated Source = "authenticated"
	// SourceKGExtraction — a knowledge-graph PERSON entity mention. An LLM
	// extraction over free text: false positives (a company named after a
	// person) and, more importantly, FALSE NEGATIVES (a person referred to by
	// pronoun or nickname). The widest net available and the least reliable.
	SourceKGExtraction Source = "kg_extraction"
	// SourceOperatorAsserted — a human said so. Trusted, but recorded as an
	// assertion rather than a derivation so it can be revisited.
	SourceOperatorAsserted Source = "operator_asserted"
	// SourceMessageAuthor — the writer the server recorded for a task message or a
	// chat turn is an account, key or chat identity of the subject. The conversations
	// and notes found through them have it too. A link like this is stored while a
	// restriction is in force and before an erasure runs; otherwise a report makes it when it runs.
	SourceMessageAuthor Source = "message_author"
)

// Confidence is how much weight a link bears in a report. It exists so that a
// report can be honest about the difference between knowing and guessing.
type Confidence string

// Confidence levels, ordered. A binder may downgrade its own confidence but
// never upgrade it — see Link.Validate.
const (
	ConfidenceCertain  Confidence = "certain"
	ConfidenceProbable Confidence = "probable"
	ConfidencePossible Confidence = "possible"
)

// DefaultConfidence is the confidence a Source carries unless a binder
// downgrades it. Centralised so a new binder cannot quietly claim certainty.
func DefaultConfidence(s Source) (Confidence, error) {
	switch s {
	case SourceAuthenticated, SourceOperatorAsserted, SourceMessageAuthor:
		return ConfidenceCertain, nil
	case SourceKGExtraction:
		return ConfidencePossible, nil
	default:
		return "", fmt.Errorf("datasubject: unknown source %q", s)
	}
}

// Exclusivity records whether a row is only about one subject. It is what lets
// erasure distinguish "delete this row" from "this needs the shared-row
// decision", because a chunk naming two people cannot be half-deleted and
// Art 15(4) forbids handing it over whole.
type Exclusivity string

const (
	// ExclusiveRow — the row is about this subject alone, so erasure may
	// delete it outright.
	ExclusiveRow Exclusivity = "exclusive"
	// SharedRow — other subjects appear in the same row. Governed by the
	// ground-dependent shared-row policy (design §5.3).
	SharedRow Exclusivity = "shared"
	// UnknownExclusivity — not yet determined. Treated as SHARED by consumers,
	// because assuming exclusivity would authorise deleting another person's
	// data on a guess.
	UnknownExclusivity Exclusivity = "unknown"
)

// TreatAsShared reports whether an exclusivity value must be handled under the
// shared-row rules. Unknown counts as shared: the safe direction is to require
// a decision, not to authorise a delete.
func (e Exclusivity) TreatAsShared() bool { return e != ExclusiveRow }

// LinkableTable is a table the erasure/export executor knows how to handle.
//
// Closed set, mirroring the discipline the retention sweeper applies to its own
// table names: a link may never name a table no executor can act on, or an
// erasure would silently skip it while reporting success.
type LinkableTable string

// The closed set of linkable tables. Adding one means the erasure and export
// executors must know how to act on it; see linkableTables for the rationale
// each carries.
const (
	TableChatAuditLog        LinkableTable = "chat_audit_log"
	TableTaskMessages        LinkableTable = "task_messages"
	TableProjectMemoryChunks LinkableTable = "project_memory_chunks"
	TableArtifacts           LinkableTable = "artifacts"
	TableExtractedDocuments  LinkableTable = "extracted_documents"
	TableChannelSessions     LinkableTable = "channel_sessions"
	TableKnowledgeEntities   LinkableTable = "knowledge_entities"
	TableOperatorProfile     LinkableTable = "operator_profile"
	TableUserIdentities      LinkableTable = "user_identities"
	TableUsers               LinkableTable = "users"
)

// linkableTables is the closed set, with the reason each is in it.
var linkableTables = map[LinkableTable]string{
	TableChatAuditLog:        "chat turns carry user_message + user_id",
	TableTaskMessages:        "operator-authored task conversation",
	TableProjectMemoryChunks: "RAG chunks derived from mail, documents, chat",
	TableArtifacts:           "uploads; erasure composes with the artifact cascade",
	TableExtractedDocuments:  "extraction of an upload, incl. OCR text and transcripts",
	TableChannelSessions:     "per-channel conversation history, row id <kind>/<session_id>",
	TableKnowledgeEntities:   "a PERSON entity IS data about that person",
	TableOperatorProfile:     "structured profile the assistant keeps on a person",
	TableUserIdentities:      "the identity mapping itself",
	TableUsers:               "the name on the person's account; an erasure replaces it and keeps the row",
}

// UncoveredTable is a personal-data-bearing table the subject axis does NOT
// link, with the reason.
//
// This map is the point of the coverage test. A table that is neither linkable
// nor listed here is a gap nobody can see — an erasure would silently miss it
// while the report claimed success. Forcing every ROPA-inventoried table into
// one of the two sets means the omission has to be argued for in writing.
//
// THREE DISTINCT REASONS live here, and conflating them would hide a gap — so
// each entry's text says which one it is:
//
//  1. RETAINED under a legal exemption (Art 17(3)(b), Art 32) — the data stays,
//     lawfully, and the erasure report names it as a retained category.
//  2. ERASED TRANSITIVELY — no exemption at all; an ON DELETE CASCADE from a
//     linkable parent already erases it in satisfaction of Art 17(1). Not
//     linkable because a link to a row that cannot outlive its parent would
//     index nothing.
//  3. ERASED BY ANOTHER KEY — `embedding_cache` has no subject or project
//     column, so an erasure and a project deletion evict it by content hash,
//     and a cached recall query is bounded by its window alone.
//
// EVERY REASON IS READ BY THE PERSON who asked: retainedCategories copies it
// into the access and the erasure report, so it is in plain words (Art 12(1),
// GitHub #1407). Mechanisms belong in a comment.
//
// The 2026-07-29 additions came from extending the ROPA inventory: the coverage
// test reads that document, so tables it never named were tables nothing checked.
var UncoveredTable = map[string]string{
	"tool_audit_log": "Kept under Art 17(3)(b): the record of what the tools did, for security and accountability (Art " +
		"32(1)(c)). Personal data appears in it only by the way, inside the values a tool was given.",
	"admin_audit": "Kept under Art 17(3)(b): the record of what administrators did, for security and accountability.",
	"security_incidents": "Kept under Art 17(3)(b): the record that a personal-data breach was assessed and handled (Art 33(5)). " +
		"Erasing it on request would destroy the controller's own evidence.",
	"data_subject_requests": "Kept under Art 17(3)(b) and Art 5(2): the record that requests like yours were answered, your own " +
		"included. Erasing it would destroy the evidence that the erasure happened.",
	"channel_disclosure_log": "Kept: the evidence that people were told they talk to an AI (AI Act Art 50 and 99). No cleanup and no " +
		"request removes it.",
	"ai_output_marks": "Kept: the evidence that AI output was marked (AI Act Art 50(2)). It holds a fingerprint of each text and " +
		"its signed mark, not the text. No cleanup and no request removes it.",
	"ai_mark_keys": "Kept: the public keys that signed the marks on AI output (AI Act Art 50(2)). It holds no personal data.",

	// --- added 2026-07-29 when the ROPA inventory was extended ---
	//
	// These were personal-data-bearing tables that the ROPA did not name, so the
	// coverage test could not see them. Classifying them is the point of that
	// test; each needed a decision, not a default.

	"entity_mentions": "Erased under Art 17(1) together with the memory record or the person entry it belongs to. No legal ground " +
		"to keep it is claimed.",

	"memory_embed_queue": "Erased under Art 17(1) together with the memory record it belongs to. A short-lived work list that holds " +
		"the number of the record and a time, no content.",

	"memory_embed_dlq": "Erased under Art 17(1) together with the memory record it belongs to. A list of records that could not be " +
		"processed: the number of the record and the last error, no content.",

	"embedding_cache": "Stored search vectors have no link to a person. An erasure under Art 17(1) and the deletion of a project " +
		"remove those of the deleted text. Cached search queries stay until the period the operator set; with no " +
		"period set, they stay.",

	"memory_retrieval_audit": "Kept under Art 17(3)(b) and Art 32(1): the security record of what was searched and by whom. The search " +
		"text can name a person.",

	"autonomy_evaluations": "Kept under Art 17(3)(b): the record of what the system decided to do by itself and why. A proposal it " +
		"wrote can name a person; passwords and keys are removed first. It is kept as long as the record of tool " +
		"use.",

	"memory_policy_evaluations": "Kept under Art 17(3)(b) and Art 32(1): the security record of each decision to show or withhold a memory " +
		"record. It holds the API key or paired device that asked, not the query or the content. When the " +
		"retention sweeper is on, it deletes them after 30 days (allowed) and 365 days (blocked) by default.",

	"tasks": "The row is not erased, and no Art 17(3) exemption is claimed: a task keeps the account id or API key id that started it, never a " +
		"name. Once the account's name is replaced (users), the id leads to an account without a name; it can still " +
		"identify the person to someone who holds other records of the account, an audit record included, and the " +
		"controller assesses that. " +
		"The id goes with the task: 60 days after the task ends by default when the retention sweeper is on. With the " +
		"sweeper off, the default, tasks are kept until their project is deleted. " +
		"In the instructions and results of the tasks the person started, the person is masked. The tasks of other people " +
		"are not searched for the person.",

	"missions": "The row is not erased, and no Art 17(3) exemption is claimed: a mission is shared work. The person is masked in the " +
		"charter, messages, events and reports of the missions they started or wrote to; the id of the account that " +
		"started it stays. The missions of other people are not searched for the person.",

	"task_llm_usage": "Not erased, and no Art 17(3) exemption is claimed: what each model call cost, with the API key id or the chat's " +
		"id, and no text. The ledger's sums would be wrong without the rows. The ids go with the row: 90 days " +
		"after the call by default when the retention sweeper is on.",

	"api_keys": "The row stays, and no Art 17(3) exemption is claimed, because records of past work refer to its id; its label is replaced. An erasure does not revoke the " +
		"key: the administrator revokes it.",

	"broker_actions": "Kept under Art 17(3)(b): the record of an action that somebody approved and Vornik carried out, with what was " +
		"sent. Its fingerprint ties the approval to the content, so a masked record would prove nothing.",

	"web_write_actions": "Kept under Art 17(3)(b): the record of a web form that was sent after somebody approved it, with what was sent. " +
		"A masked record would not prove what was approved.",

	"write_decisions": "Kept under Art 17(3)(b) and Art 32(1): the security record of why a write to an outside service was allowed or " +
		"refused. It goes with its task.",

	"task_credentials": "Not erased, and no Art 17(3) exemption is claimed: the password of a page that a task published, stored " +
		"encrypted, with the page's address. It goes with its task.",

	"task_chat_messages": "The rows of the person's own Telegram chat are erased. For Slack a row holds the ids of the chat and of a " +
		"message, no text, and stays; no Art 17(3) exemption is claimed. It goes with its task.",

	"mission_chat_messages": "The rows of the person's own Telegram chat are erased, and the person is masked in the question that a row " +
		"holds in the missions they started or wrote to. For Slack the ids of the chat and of a message stay; no " +
		"Art 17(3) exemption is claimed. The row goes with its mission.",

	"chat_memory_write_audit": "Kept under Art 17(3)(b): the record that you allowed a note to be saved for everyone in a project. It holds " +
		"your chat id and a fingerprint of the note, not the note. When the retention sweeper is on, it is deleted 97 days " +
		"after you allowed it.",

	"knowledge_edges": "Erased under Art 17(1) together with the person entry or the last memory record it belongs to. No legal " +
		"ground to keep it is claimed.",

	"project_gists": "Not erased, and no Art 17(3) exemption is claimed: a summary and a list of frequent words that the system makes " +
		"from the memory of a project. It is made again from what is left, or deleted 7 days after the last time by default when " +
		"the retention sweeper is on.",

	"execution_ratings": "Not erased, and no Art 17(3) exemption is claimed: who rated the result of a task. In the reasons written about " +
		"the tasks the person started, the person is masked. The id of the person who gave a rating stays: 400 days by default " +
		"when the retention sweeper is on.",

	"memory_ingest_audit": "Kept under Art 17(3)(b): the record of what was taken into memory and on whose authority. It holds a " +
		"fingerprint of the content and the decisions, not the content. A file or source name in it can name a " +
		"person.",

	"memory_eviction_audit": "Kept under Art 17(3)(b): the record that a memory record was removed, also by an erasure. Erasing it " +
		"would destroy the evidence that the erasure happened. It holds a fingerprint of the content, not the " +
		"content.",

	"memory_eviction_runs": "Kept under Art 17(3)(b): for each removal, the record of what else went with the memory records (people " +
		"and links in the knowledge graph, copies set aside, stored search vectors). It holds counts, who carried " +
		"it out and the reason they typed, no content.",

	"data_subjects": "Kept under Art 17(3)(b) and Art 5(2): the entry that says who a request was about. The record of your " +
		"requests refers to it, so it stays as long as they do.",

	"data_subject_identifiers": "Kept under Art 17(3)(b): the identifiers that tie a request to you. Without them the record of your " +
		"requests would point to nobody.",

	"data_subject_restrictions": "Kept under Art 17(3)(b) and Art 5(2): the record that a restriction under Art 18 was imposed, on which " +
		"ground, and when and why it was lifted.",

	"data_subject_links": "The working list of the records that concern you. An entry goes when the record it points to is erased " +
		"(Art 17(1)). What was erased stays in the report of your request, kept under Art 17(3)(b).",
}

// UncoveredPlaces are the places outside the database that an erasure does not
// change, with the reason. Both reports name them beside UncoveredTable.
var UncoveredPlaces = map[string]string{
	"the daemon's log": "Not erased: the running log of the service holds account, key and chat ids, and can hold a name in an error. It is " +
		"written to the host's journal or the container's log, outside the database, and goes when the host rotates it. " +
		"The administrator can shorten that time or delete the log.",
	"the configuration": "Not erased: a chat id in the list of allowed users (telegram.allowed_users) is a setting that the administrator " +
		"made. The administrator removes it from the configuration file; until then the person can still write to the bot.",
}

// ValidateTable reports whether a table may appear in a link.
func ValidateTable(name string) error {
	if _, ok := linkableTables[LinkableTable(name)]; ok {
		return nil
	}
	if reason, ok := UncoveredTable[name]; ok {
		return fmt.Errorf("datasubject: table %q is deliberately not linkable: %s", name, reason)
	}
	return fmt.Errorf("datasubject: table %q is not in the closed linkable set and is not listed as uncovered — "+
		"add it to one, with a reason, before linking to it", name)
}

// LinkableTables returns the closed set, sorted, for docs and diagnostics.
func LinkableTables() []string {
	out := make([]string, 0, len(linkableTables))
	for t := range linkableTables {
		out = append(out, string(t))
	}
	sort.Strings(out)
	return out
}

// Identifier is something we believe identifies a subject.
type Identifier struct {
	Kind       string // 'user_id' | 'operator_id' | 'channel' | 'email' | 'kg_entity'
	Value      string
	Source     Source
	Confidence Confidence
}

// Link says: this subject appears in this row of this table.
type Link struct {
	Table       LinkableTable
	RowID       string
	ProjectID   string // empty for global tables
	Source      Source
	Confidence  Confidence
	Exclusivity Exclusivity
	// CreatedAt is when the link was made: when the row was tied to this
	// person, not when the data was obtained (GDPR design §4.23).
	CreatedAt time.Time
}

// Subject is a person the deployment holds data about.
type Subject struct {
	ID          string
	DisplayName string
	// RequestState is non-empty while a rights request is being served, so a
	// half-finished erasure is visible rather than silently inconsistent.
	RequestState string
}

// Validate checks a link is well-formed before it reaches the database.
//
// Deliberately strict about Source/Confidence pairing: a binder that claimed
// `certain` for a KG extraction would poison every downstream report, and the
// report is the whole product here.
func (l Link) Validate() error {
	if err := ValidateTable(string(l.Table)); err != nil {
		return err
	}
	if strings.TrimSpace(l.RowID) == "" {
		return fmt.Errorf("datasubject: link row id is required")
	}
	if l.Table == TableChannelSessions {
		// The primary key is (kind, session_id): a bare session id is ambiguous.
		if _, _, err := ParseChannelSessionRowID(l.RowID); err != nil {
			return err
		}
	}
	want, err := DefaultConfidence(l.Source)
	if err != nil {
		return err
	}
	if l.Confidence == "" {
		return fmt.Errorf("datasubject: link confidence is required (source %q defaults to %q)", l.Source, want)
	}
	if !confidenceAtMost(l.Confidence, want) {
		return fmt.Errorf("datasubject: source %q cannot claim confidence %q (maximum %q) — "+
			"a binder may downgrade its confidence but never upgrade it", l.Source, l.Confidence, want)
	}
	switch l.Exclusivity {
	case ExclusiveRow, SharedRow, UnknownExclusivity:
	default:
		return fmt.Errorf("datasubject: invalid exclusivity %q", l.Exclusivity)
	}
	return nil
}

// confidenceRank orders confidence so a binder cannot upgrade its own.
func confidenceRank(c Confidence) int {
	switch c {
	case ConfidenceCertain:
		return 3
	case ConfidenceProbable:
		return 2
	case ConfidencePossible:
		return 1
	default:
		return 0
	}
}

func confidenceAtMost(got, ceiling Confidence) bool {
	g, c := confidenceRank(got), confidenceRank(ceiling)
	return g != 0 && g <= c
}
