// Package misscontract declares, once, what every single-entity repository
// lookup returns when the row it asks for is absent.
//
// It exists because there was no convention. An audit on 2026-08-19 found
// 28 methods returning persistence.ErrNotFound on a miss and 7 returning
// (nil, nil) on the sqlite backend, 29 and 8 on postgres — and
// KnowledgeEntityRepository.Get disagreeing with itself across the two. An
// author writing a test double for such a method was guessing, and guessing
// strict is the direction that silently certifies: fakeExtractedDocRepo.Get
// returned an error where production returned (nil, nil), so every test took
// the err != nil branch, none reached the dereference below it, and the
// resulting nil-pointer panic crash-looped the daemon 28 times in ten
// minutes on document-ingest's first run (7f0b5337, 4e7b4910).
//
// The package deliberately does not import testing: cmd/lint-lld-contracts
// links it to enforce the contract statically. The assertion helper that
// wraps it for tests lives in internal/persistence/repotest.
package misscontract

import (
	"errors"
	"fmt"

	"vornik.io/vornik/internal/persistence"
)

// MissBehavior is what a single-entity lookup produces for an absent row.
type MissBehavior int

const (
	// MissErrNotFound means the lookup returns (nil, persistence.ErrNotFound)
	// for an absent row. This is the convention; every registered key
	// declares it.
	MissErrNotFound MissBehavior = iota

	// MissNilNil means the lookup returns (nil, nil) and absence is ordinary.
	//
	// No key declares this today — the backends were normalised to
	// ErrNotFound so that a double author cannot guess wrong. It stays in
	// the vocabulary so that a future deliberate exception is expressible
	// and therefore visible, rather than reappearing by accident.
	MissNilNil
)

func (b MissBehavior) String() string {
	switch b {
	case MissErrNotFound:
		return "MissErrNotFound"
	case MissNilNil:
		return "MissNilNil"
	default:
		return fmt.Sprintf("MissBehavior(%d)", int(b))
	}
}

// Contract maps "<Interface>.<Method>" to the behaviour an absent row
// produces. Every single-entity lookup on a persistence interface is either
// registered here or named in Excluded; cmd/lint-lld-contracts fails the
// build when a lookup is in neither, so the table cannot rot as interfaces
// grow.
var Contract = map[string]MissBehavior{
	"A2APushConfigRepository.Get":                  MissErrNotFound, // *A2APushConfig
	"AIOutputMarkRepository.Get":                   MissErrNotFound, // *AIOutputMark — an unknown hash is a miss (#117)
	"ApplyJournalRepository.Get":                   MissErrNotFound, // *ConfigApplyJournal
	"ApplyJournalRepository.OpenForProposal":       MissErrNotFound, // *ConfigApplyJournal — no open row is a miss, not a state
	"ArtifactRepository.Get":                       MissErrNotFound, // *Artifact
	"ArtifactRepository.GetByHash":                 MissErrNotFound, // *Artifact
	"AccessRevocationReader.AccessRevokedAt":       MissErrNotFound, // *time.Time
	"ChannelSessionRepository.Load":                MissErrNotFound, // *ChannelSession
	"ChatAuditRepository.GetByID":                  MissErrNotFound, // *ChatAuditEntry
	"ChatMemoryWriteConfirmationRepository.Get":    MissErrNotFound, // *ChatMemoryWriteConfirmation
	"CompanionSubscriptionRepository.GetByKey":     MissErrNotFound, // *CompanionSubscription — a key with no subscription (#1115)
	"CompanionSubscriptionRepository.GetByRequest": MissErrNotFound, // *CompanionSubscription — no row waits on the request (#1150 C1-F4)
	"CorpusEpochRepository.GetEpoch":               MissErrNotFound, // *CorpusEpoch
	"CostTuningCanaryRepository.GetByProposalID":   MissErrNotFound, // *CostTuningCanary
	"CrossProjectCallRepository.GetByCalleeTaskID": MissErrNotFound, // *CrossProjectCall
	"CrossProjectCallRepository.Get":               MissErrNotFound, // *CrossProjectCall
	"DaemonLeaderLockRepository.Get":               MissErrNotFound, // *DaemonLeaderLock
	// DeleteExpired is MissNilNil, and the difference from Get above is the
	// point: Get asking for a row that is not there is a miss, while
	// DeleteExpired matching nothing is a REFUSAL — an unknown worker, a row
	// no longer expired, or another caller first. All three are the operator
	// being told "no", not the database being told "absent", and returning
	// ErrNotFound would make a refused release indistinguishable from a broken
	// one. Issue #60; see horizontal-scaling-design.md amendment 2026-09-23.
	"DaemonLeaderLockRepository.DeleteExpired": MissNilNil, // *DaemonLeaderLock
	// (nil, nil): a PR with no review state is the ORDINARY first-delivery
	// case, and callers read it as "never reviewed, nothing in flight" — the
	// fail-toward-more-review direction. ErrNotFound here would make every
	// first push look like a failure at the one moment it is most normal.
	"ForgePRReviewStateRepository.Get": MissNilNil, // *ForgePRReviewState
	// GitHub #800: a repository with no binding row is an ordinary first
	// event, and the transition table takes nil as "no row".
	"GitHubAppTxStore.GetRepo":                           MissNilNil,      // *GitHubAppRepo
	"ExecutionQualityScoreRepository.GetByExecution":     MissErrNotFound, // *ExecutionQualityScore
	"ExecutionRatingRepository.Get":                      MissErrNotFound, // *ExecutionRating
	"ExecutionRepository.GetByTaskID":                    MissErrNotFound, // *Execution
	"StepPromptRepository.Get":                           MissErrNotFound, // *StepPrompt — a pruned or never-landed part
	"BrokerActionRepository.Get":                         MissErrNotFound, // *BrokerAction
	"MissionRepository.Get":                              MissErrNotFound, // *Mission (GitHub #1230)
	"MissionRepository.BoundChat":                        MissErrNotFound, // *MissionChat — the chat talks to no mission (GitHub #1378)
	"TaskChatMessageRepository.Get":                      MissErrNotFound, // the message is about no task (GitHub #1382)
	"TaskChatMessageRepository.LastInThread":             MissErrNotFound, // no task message in the thread
	"MissionRepository.ChatMessage":                      MissErrNotFound, // *MissionChatMessage — no mission sent it (GitHub #1378)
	"MissionRepository.ClaimDue":                         MissErrNotFound, // *Mission — none is due (GitHub #1230)
	"CompanionCallTickets.ConsumeCallTicket":             MissErrNotFound, // *CompanionCallTicket (GitHub #1227): unknown, used or expired
	"CompanionOAuthRepository.ActiveOAuthAccessToken":    MissErrNotFound, // *OAuthToken — not live is a miss (#673)
	"CompanionOAuthRepository.ConsumeOAuthCode":          MissErrNotFound, // *OAuthCode — a used code returns it with ErrOAuthConsumed
	"CompanionOAuthRepository.ConsumeOAuthDeviceCode":    MissErrNotFound, // *OAuthDeviceCode (GitHub #1024): pending or denied reads as missing; a claimed one returns it with ErrOAuthConsumed
	"CompanionOAuthRepository.OAuthDeviceCodeByUserCode": MissErrNotFound, // *OAuthDeviceCode (GitHub #1024)
	"CompanionOAuthRepository.PollOAuthDeviceCode":       MissErrNotFound, // *OAuthDeviceCode (GitHub #1024)
	"CompanionOAuthRepository.ConsumeOAuthRefreshToken":  MissErrNotFound, // *OAuthToken — a used one returns it with ErrOAuthConsumed
	"CompanionOAuthRepository.GetOAuthClient":            MissErrNotFound, // *OAuthClient
	"CompanionOAuthRepository.OAuthTokenByHash":          MissErrNotFound, // *OAuthToken
	"BrokerKeyScheduleRepository.Get":                    MissErrNotFound, // *BrokerKeySchedule (GitHub #1155)
	"WorkflowPreviewRepository.GetByRequest":             MissErrNotFound, // *WorkflowPreview (GitHub #992)
	"WorkflowPreviewRepository.Get":                      MissErrNotFound, // *WorkflowPreview (GitHub #992)
	"BrokerGrantRepository.Get":                          MissErrNotFound, // *BrokerStandingGrant
	"AgentSecretRepository.Get":                          MissErrNotFound, // *AgentSecretRow
	"ApproverDeviceRepository.GetDeviceByTokenHash":      MissErrNotFound, // *ApproverDeviceRow
	"ApproverPushRepository.GetPushSubscription":         MissErrNotFound, // *ApproverPushSubscriptionRow (#163)
	"ApproverDeviceRepository.GetPairingByClaim":         MissErrNotFound, // *ApproverPairingRow
	"ApproverDeviceRepository.GetPairing":                MissErrNotFound, // *ApproverPairingRow
	"AgentGrantRepository.GetIntegration":                MissErrNotFound, // *AgentIntegrationApproval
	"AgentGrantRepository.GetOwnedIntegration":           MissErrNotFound, // *AgentIntegrationApproval (#571 U3b)
	"AgentGrantRepository.GetWorkflowReach":              MissErrNotFound, // *AgentWorkflowApproval
	"AgentGrantRepository.GetCeiling":                    MissErrNotFound, // *AgentNamespaceBudget
	"AgentGrantRepository.GetModelDestination":           MissErrNotFound, // *AgentModelDestinationApproval
	"ApproverDeviceRepository.GetRequest":                MissErrNotFound, // *AgentApprovalRequestRow
	"ApproverDeviceRepository.ResumeDevice":              MissErrNotFound, // *ApproverDeviceRow
	"ApproverDeviceRepository.RemintEnrollmentToken":     MissErrNotFound, // *ApproverDeviceRow
	"ExecutionRepository.Get":                            MissErrNotFound, // *Execution
	"ExecutionToolGrantRepository.Current":               MissErrNotFound, // *ExecutionToolGrant
	"ExtractedDocumentRepository.GetByArtifact":          MissErrNotFound, // *ExtractedDocument
	"ExtractedDocumentRepository.Get":                    MissErrNotFound, // *ExtractedDocument
	"FixItSessionRepository.Get":                         MissErrNotFound, // *FixItSession
	"HealingTriggerOverrideRepository.Get":               MissErrNotFound, // *HealingTriggerOverride
	"IdentityRepository.GetGroupByName":                  MissErrNotFound, // *Group
	// §5.2 link codes. ConsumeLinkCode is listed because "absent, already
	// used, or expired" all answer ErrNotFound deliberately — the caller
	// must not be able to tell them apart (no oracle on whether a code
	// ever existed), so a MissNilNil here would be a security regression,
	// not a style choice.
	"LinkCodeRepository.GetLinkCode":              MissErrNotFound, // *LinkCode
	"LinkCodeRepository.ConsumeLinkCode":          MissErrNotFound, // *LinkCode
	"InstallationOnboardingSessionRepository.Get": MissErrNotFound, // *InstallationOnboardingSession
	"InstinctRepository.Get":                      MissErrNotFound, // *Instinct
	"KnowledgeEdgeRepository.Get":                 MissErrNotFound, // *KnowledgeEdge
	"KnowledgeEntityRepository.GetByCanonical":    MissErrNotFound, // *KnowledgeEntity
	"KnowledgeEntityRepository.Get":               MissErrNotFound, // *KnowledgeEntity
	"MCPOAuthTokenRepository.Get":                 MissErrNotFound, // *MCPOAuthToken
	"MemoryQuarantineRepository.Get":              MissErrNotFound, // *MemoryQuarantineItem
	// GitHub #482: no provenance record (an ingest that was never checked)
	// and no such event are ordinary answers, read by the sweep and the
	// backfill verb as "nothing here".
	"MemoryVerificationRepository.GetProvenance":        MissNilNil,      // *ChunkProvenance
	"MemoryVerificationRepository.GetVerificationEvent": MissNilNil,      // *MemoryVerificationEvent
	"OperatorIdentityLinkRepository.Get":                MissErrNotFound, // *OperatorIdentityLink
	"OperatorProfileRepository.Get":                     MissErrNotFound, // *OperatorProfile
	"ProjectSpawnRepository.GetBySpawnedProject":        MissErrNotFound, // *ProjectSpawn
	"ProjectWizardSessionRepository.Get":                MissErrNotFound, // *ProjectWizardSession
	"ProposalRepository.GetByID":                        MissErrNotFound, // *ControlPlaneProposal
	"ProposalRepository.GetByIdempotencyKey":            MissErrNotFound, // *ControlPlaneProposal — "" never matches (legacy NULL)
	"ReminderRepository.Get":                            MissErrNotFound, // *Reminder
	"SkillRepository.GetByID":                           MissErrNotFound, // *Skill
	"SkillRepository.Get":                               MissErrNotFound, // *Skill
	"TaskJudgeVerdictRepository.GetByTask":              MissErrNotFound, // *TaskJudgeVerdict
	"TaskMessageRepository.GetOpenCheckpoint":           MissErrNotFound, // *TaskMessage
	"TaskPostMortemRepository.Get":                      MissErrNotFound, // *TaskPostMortem
	"TaskRepository.GetByIdempotencyKey":                MissErrNotFound, // *Task
	"TaskRepository.Get":                                MissErrNotFound, // *Task
	"TaskScratchpadRepository.Get":                      MissErrNotFound, // *TaskScratchpad
	"TelegramPollerStateRepository.Get":                 MissErrNotFound, // *TelegramPollerState
	"TelegramThreadRepository.GetByTask":                MissErrNotFound, // *TelegramTaskThread
	"TelegramThreadRepository.GetByThread":              MissErrNotFound, // *TelegramTaskThread
	"UISessionRepository.GetActiveByTokenHash":          MissErrNotFound, // *UISession
	"WebWriteRepo.Get":                                  MissErrNotFound, // *WebWriteAction
	"WorkflowHealingCandidateRepository.Get":            MissErrNotFound, // *HealingCandidate
	"WorkflowHealingTrialRepository.Get":                MissErrNotFound, // *HealingTrial
	"WorkflowHealingTriggerRepository.Get":              MissErrNotFound, // *HealingTrigger
	"WorkflowProposalRepository.Get":                    MissErrNotFound, // *WorkflowProposal
}

// Excluded names methods that match a lookup's shape — (*T, error) — but are
// not keyed lookups, with the reason. Absence from Contract is therefore a
// stated decision rather than an oversight.
var Excluded = map[string]string{
	"DBTX.QueryContext":                            "not a repository lookup; returns *sql.Rows",
	"migrationDB.QueryContext":                     "not a repository lookup; returns *sql.Rows (the migration runner's session, #457)",
	"migrationDB.BeginTx":                          "not a repository lookup; returns *sql.Tx (the migration runner's session, #457)",
	"ChunkGraphExtractionRepository.Stats":         "aggregate over a set; always produces a value",
	"MemoryRetrievalAuditRepository.FeedbackStats": "aggregate over a set; always produces a value",
	"MissionRepository.AddReport":                  "a write; the row it returns is the earlier report of the same text, nil when there was none (GitHub #1348)",
	"SkillRepository.Upsert":                       "a write that returns the stored row, not a lookup",
	"MemoryVerificationRepository.RestoreVerificationEvent": "a write that returns the restore event it recorded, " +
		"not a lookup; an unknown event id is an error",
	"MemoryVerificationRepository.SurveySelfCertified": "aggregate over a project; always produces a value (GitHub #550)",
	"MemoryVerificationRepository.DemoteSelfCertified": "a write that returns the demote event it recorded, " +
		"not a lookup (GitHub #550)",
	"TaskRepository.LeaseTask": "a queue poll: an empty queue is the common case, not a miss",
	// APIKeyRepository answers with its own ErrAPIKeyNotFound sentinel, which
	// is a standalone errors.New and NOT persistence.ErrNotFound — so this
	// two-value vocabulary cannot describe it. Neither method invents a third
	// convention; both are excluded and the suite asserts the sentinel
	// directly.
	//
	// LookupActiveByHash was DECLARED MissErrNotFound until 2026-09-21, which
	// was false — errors.Is(err, persistence.ErrNotFound) is false for every
	// API-key miss. It survived because nothing called AssertMiss for it: a
	// claim with no check behind it, inside the table whose purpose is to stop
	// exactly that. The comment that used to sit here named the inconsistency
	// and left it in place; it is now closed, and
	// RunAPIKeyRepositorySuite/LookupActiveByHash_absent_is_ErrAPIKeyNotFound
	// asserts both halves — that the sentinel IS returned, and that it is NOT
	// persistence.ErrNotFound, so a future wrap cannot make this exclusion
	// silently stale.
	//
	// Wrapping the sentinel so the original declaration became true was
	// considered and refused: it would change what
	// errors.Is(err, persistence.ErrNotFound) returns on AUTH paths
	// (git_http_auth, companion_mcp), which is a security-adjacent behaviour
	// change needing its own measurement rather than a drive-by.
	"APIKeyRepository.GetByID":            "returns ErrAPIKeyNotFound, a sentinel this vocabulary cannot express; asserted directly in RunAPIKeyRepositorySuite",
	"APIKeyRepository.LookupActiveByHash": "returns ErrAPIKeyNotFound, a sentinel this vocabulary cannot express; asserted directly in RunAPIKeyRepositorySuite",
}

// Behavior returns the declared behaviour for key.
func Behavior(key string) (MissBehavior, bool) {
	b, ok := Contract[key]
	return b, ok
}

// Check reports whether the (value, error) pair a lookup returned for an
// absent row satisfies the contract registered for key. It returns nil when
// the pair conforms. An unregistered key is itself an error, so that a typo
// in a caller's key cannot pass vacuously.
func Check(key string, valueIsNil bool, err error) error {
	want, ok := Behavior(key)
	if !ok {
		if reason, excluded := Excluded[key]; excluded {
			return fmt.Errorf("%s is excluded from the miss contract (%s)", key, reason)
		}
		return fmt.Errorf("%s is not registered in the miss contract", key)
	}
	if cerr := CheckBehavior(want, valueIsNil, err); cerr != nil {
		return fmt.Errorf("%s: %w", key, cerr)
	}
	return nil
}

// CheckBehavior reports whether a (value, error) pair satisfies want.
func CheckBehavior(want MissBehavior, valueIsNil bool, err error) error {
	if !valueIsNil {
		return fmt.Errorf("a miss returned a non-nil value; %s requires a nil value", want)
	}
	switch want {
	case MissErrNotFound:
		if err == nil {
			return errors.New("a miss returned a nil error; the contract is persistence.ErrNotFound")
		}
		if !errors.Is(err, persistence.ErrNotFound) {
			return fmt.Errorf("a miss returned %v; the contract is persistence.ErrNotFound", err)
		}
		return nil
	case MissNilNil:
		if err != nil {
			return fmt.Errorf("a miss returned %v; the contract is a nil error", err)
		}
		return nil
	default:
		return fmt.Errorf("unknown miss behaviour %s", want)
	}
}
