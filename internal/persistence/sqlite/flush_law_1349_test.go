package sqlite

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// accessFiles hold who may do what, and what is known about a person. Every
// write in them is flushed or has its reason in notFlushed.
var accessFiles = regexp.MustCompile(`^(account_transition|agent_connector|agent_grant|agent_secret|api_key|approver_|broker_grant|companion_|github_app_|identity_|link_code|mcp_oauth|operator_|project_data_cleanup|ui_session)|/subjectstore/`)

// takesAway names a write that belongs on the list wherever it is.
var takesAway = regexp.MustCompile(`^(Anonymi|Consume|Delete|Deny|Disable|Erase|Forget|Purge|Redact|Redeem|Remove|Replace|Revoke|Stop|Suspend|Wipe|Withdraw)|(Removed|Revoked|Disabled)$`)

const (
	adds       = "gives access or adds a record; lost, the person sees it missing and does it again"
	bookkeep   = "bookkeeping: a time, a counter or a delivery mark; no access depends on it"
	repeats    = "automatic; the next pass does it again"
	undecided  = "a lost decision leaves the request open: nothing happens until a person decides again"
	stepOf     = "one step of an erasure; SaveRequestReport and SaveRequest, which end it, flush"
	readOnly   = "writes nothing itself"
	stub       = "does nothing on SQLite"
	laterFlush = "the publication after it flushes (Finish, or the config journal), and with it every commit before"
	system     = "the daemon's own cleanup, not a person's request"
)

// notFlushed is every write of that kind that does not flush, and why. The
// flush loop puts these on disk within about a second (GitHub #1349).
var notFlushed = map[string]string{
	"AccountTransitionRepository.Recover":                        repeats,
	"AgentGrantRepository.UpsertConnectorInstall":                bookkeep,
	"AgentGrantRepository.DeleteConnectorInstall":                bookkeep,
	"AgentGrantRepository.CreateOwnedIntegration":                adds,
	"AgentGrantRepository.SetIntegrationIdentity":                bookkeep,
	"AgentGrantRepository.UpsertModelDestination":                adds,
	"APIKeyRepository.TouchLastUsed":                             bookkeep,
	"APIKeyRepository.UpdateDefaultRepoScope":                    "a default for searches, not a limit",
	"ApproverDeviceRepository.AckNotice":                         bookkeep,
	"ApproverDeviceRepository.AdmitShare":                        bookkeep,
	"ApproverDeviceRepository.ClaimApply":                        repeats,
	"ApproverDeviceRepository.CreateRequestCapped":               adds,
	"ApproverDeviceRepository.DecideWithChoice":                  undecided,
	"ApproverDeviceRepository.DismissApplyFailed":                bookkeep,
	"ApproverDeviceRepository.ExpireShares":                      repeats,
	"ApproverDeviceRepository.MarkApplied":                       repeats,
	"ApproverDeviceRepository.MarkApplyFailed":                   repeats,
	"ApproverDeviceRepository.PruneNoticeAcks":                   repeats,
	"ApproverDeviceRepository.RecordPushResult":                  bookkeep,
	"ApproverDeviceRepository.ResetForRetry":                     undecided,
	"ApproverDeviceRepository.SetRedeemHookForTest":              "a test seam",
	"ApproverDeviceRepository.TouchDevice":                       bookkeep,
	"ApproverDeviceRepository.UpsertPushSubscription":            adds,
	"ApproverDeviceRepository.WithdrawRequest":                   undecided,
	"BrokerGrantRepository.AdvanceDigest":                        bookkeep,
	"BrokerGrantRepository.ApproveSeedAndCreate":                 adds,
	"BrokerGrantRepository.ApproveUnderGrant":                    "the use is on disk before the action is sent: ClaimForExecution flushes all commits before it",
	"BrokerGrantRepository.ConfirmAccountGuarded":                adds,
	"BrokerGrantRepository.ConfirmGuarded":                       adds,
	"CompanionEventRepository.Record":                            bookkeep,
	"CompanionHintRepository.Apply":                              bookkeep,
	"CompanionOAuthRepository.CreateCallTicket":                  adds,
	"CompanionOAuthRepository.CreateOAuthClient":                 adds,
	"CompanionOAuthRepository.CreateOAuthCode":                   adds,
	"CompanionOAuthRepository.CreateOAuthDeviceCode":             adds,
	"CompanionOAuthRepository.CreateOAuthToken":                  adds,
	"CompanionOAuthRepository.DecideOAuthDeviceCode":             undecided,
	"CompanionOAuthRepository.DeleteIdleOAuthClients":            repeats,
	"CompanionOAuthRepository.PollOAuthDeviceCode":               bookkeep,
	"CompanionOAuthRepository.SlowDownOAuthDeviceCode":           bookkeep,
	"CompanionOAuthRepository.TouchOAuthClient":                  bookkeep,
	"CompanionOAuthRepository.UpsertOAuthDocumentClient":         adds,
	"CompanionOIDCTrustRepository.CreateOIDCTrust":               adds,
	"CompanionOIDCTrustRepository.TouchOIDCTrust":                bookkeep,
	"CompanionPushOutbox.ClearResumedSteeringPushes":             bookkeep,
	"CompanionPushOutbox.ClearSteeringPush":                      bookkeep,
	"CompanionPushOutbox.MarkActionPushed":                       bookkeep,
	"CompanionPushOutbox.MarkTaskPushed":                         bookkeep,
	"CompanionSubscriptionRepository.Activate":                   adds,
	"CompanionSubscriptionRepository.AdvanceCursor":              bookkeep,
	"CompanionSubscriptionRepository.ClearPendingURL":            "the pending address was never used",
	"CompanionSubscriptionRepository.DeletePending":              "the pending subscription was never used",
	"CompanionSubscriptionRepository.HoldPendingURL":             adds,
	"CompanionSubscriptionRepository.MarkFailing":                bookkeep,
	"CompanionSubscriptionRepository.PromotePendingURL":          adds,
	"CompanionSubscriptionRepository.Upsert":                     adds,
	"AccountTransitionRepository.ReadDecisionEpoch":              bookkeep,
	"AccountTransitionRepository.Begin":                          laterFlush,
	"AccountTransitionRepository.BeginConfig":                    laterFlush,
	"ChatMemoryWriteConfirmationRepository.DeleteExpired":        repeats,
	"ClusterNodeRepository.DeleteByInstanceID":                   system,
	"ClusterNodeRepository.DeleteStale":                          system,
	"EntityMentionRepository.DeleteForChunk":                     system,
	"ExecutionHintRepository.ConsumePending":                     "a hint for a running step, not a code that opens anything",
	"ExecutionRatingRepository.DeleteOlderThan":                  repeats,
	"GitHubAppManifestStateRepository.PutManifestState":          adds,
	"IdentityRepository.CreateUser":                              adds,
	"IdentityRepository.CreateGroup":                             adds,
	"IdentityRepository.AddGroupMember":                          adds,
	"IdentityRepository.BindIdentity":                            adds,
	"IdentityRepository.MigrateIdentityExternalID":               repeats,
	"IdentityRepository.RefreshIdentityLabel":                    repeats,
	"IdentityRepository.TouchIdentityLastUsed":                   bookkeep,
	"LeaderLockRepository.DeleteExpired":                         system,
	"LinkCodeRepository.CreateLinkCode":                          adds,
	"MCPOAuthTokenRepository.MarkNeedsReconnect":                 repeats,
	"MCPOAuthTokenRepository.InvalidateStaleRedirectURIs":        repeats,
	"MCPOAuthTokenRepository.ReplaceTokens":                      "seals the same token again; the next start repeats it",
	"OperatorIdentityLinkRepository.Upsert":                      adds,
	"PackageContributionRepository.ReplaceContributions":         system,
	"PackageContributionRepository.DeleteContributions":          system,
	"TaskCredentialRepository.ReplaceValue":                      "seals the same value again; the next start repeats it",
	"TaskRepository.Delete":                                      system,
	"TaskWatcherRepository.RemoveWatchers":                       system,
	"UISessionRepository.CreateSession":                          adds,
	"UISessionRepository.TouchSession":                           bookkeep,
	"UISessionRepository.DeleteExpiredSessions":                  repeats,
	"channelSessionEraser.DeleteSession":                         stepOf,
	"channelSessionEraser.WriteSession":                          stepOf,
	"IncidentRepository.Create":                                  adds,
	"IncidentRepository.Save":                                    adds,
	"ghTx.InsertDelivery":                                        "inside ApplyInstallationEvent, which flushes",
	"ghTx.PruneDeliveries":                                       "inside ApplyInstallationEvent, which flushes",
	"ghTx.UpsertRepo":                                            "inside ApplyInstallationEvent, which flushes",
	"ghTx.InsertRepo":                                            "inside ApplyInstallationEvent, which flushes",
	"ghTx.SetSuspended":                                          "inside ApplyInstallationEvent, which flushes",
	"Repository.AnonymiseAccount":                                stepOf,
	"Repository.ApplyProfile":                                    stepOf,
	"Repository.DeleteRow":                                       stepOf,
	"Repository.DeleteRowDerived":                                stepOf,
	"Repository.DeleteExtractedDocument":                         stepOf,
	"Repository.EvictAssembledTraces":                            stepOf,
	"Repository.ApplyTurn":                                       stepOf,
	"Repository.ApplyPayload":                                    stepOf,
	"Repository.RecordEscalation":                                bookkeep,
	"Repository.CreateSubject":                                   adds,
	"Repository.AddIdentifier":                                   adds,
	"Repository.AddLink":                                         adds,
	"Repository.AddLinkIfAbsent":                                 adds,
	"Repository.CreateRequest":                                   adds,
	"Repository.ReassignLinks":                                   "moves an index entry; nothing is erased",
	"AccountTransitionRepository.Abort":                          "calls Finish, which flushes",
	"APIKeyRepository.Create":                                    adds,
	"ApproverDeviceRepository.CreateRequest":                     adds,
	"ApproverDeviceRepository.Decide":                            undecided,
	"ApproverDeviceRepository.ExpirePending":                     repeats,
	"ApproverDeviceRepository.ExpirePendingRows":                 repeats,
	"BrokerGrantRepository.Confirm":                              adds,
	"BrokerGrantRepository.ConfirmAccount":                       adds,
	"BrokerGrantRepository.SetGrantHookForTest":                  "a test seam",
	"CompanionHintRepository.TouchFetch":                         bookkeep,
	"CompanionHintRepository.TouchUpload":                        bookkeep,
	"ExecutionLiveEventRepository.DeleteOlderThan":               stub,
	"ProfileUseAuditRepository.DeleteAllForOperator":             stub,
	"ReminderRepository.Delete":                                  stub,
	"WorkflowHealingOverrideRepository.Delete":                   stub,
	"MCPOAuthTokenRepository.WithRefreshLock":                    readOnly,
	"CompanionOAuthRepository.OAuthFamilyRevoked":                readOnly,
	"GitHubAppBindingRepository.SuspendedGitHubAppInstallations": readOnly,
	"Repository.ChannelSessionEraser":                            readOnly,
	"ProjectDataCleanupRepository.RestrictedRecords":             readOnly,
	"timeCol.Scan":                   readOnly,
	"Repository.Reach":               readOnly,
	"Repository.CollectItems":        readOnly,
	"Repository.Provenance":          readOnly,
	"Repository.PersonRecordItems":   readOnly,
	"Repository.LinksWithAuthored":   readOnly,
	"Repository.PersonScope":         readOnly,
	"Repository.DeletePersonRows":    "personTx flushes the commit",
	"Repository.MaskNamed":           "personTx flushes the commit",
	"Repository.SessionOwner":        readOnly,
	"Repository.SetTranscriptHooks":  readOnly,
	"Repository.SaveRestrictionLift": adds,
}

// TestAccessWritesFlush1349: a write that takes access away or erases on a
// person's request is on disk before it answers, so a power loss cannot undo
// it. The test reads the source, so a new write of that kind must flush or be
// put on the list with its reason. It does not see the repositories that both
// drivers share (persistence.NewSQL…): one of those with such a write gets a
// wrapper here, as the broker keys' schedules have.
func TestAccessWritesFlush1349(t *testing.T) {
	var files []string
	for _, dir := range []string{"*.go", "../subjectstore/*.go"} {
		found, err := filepath.Glob(dir)
		if err != nil || len(found) == 0 {
			t.Fatalf("%s: %d files (%v)", dir, len(found), err)
		}
		files = append(files, found...)
	}
	method := regexp.MustCompile(`(?ms)^func \(\w+ \*?(\w+)\) ([A-Z]\w*)\(.*?^}`)
	writes := regexp.MustCompile(`ExecContext|BeginTx|RunInTx|withTx|\.transaction\(|UPDATE |INSERT INTO|DELETE FROM|DeleteCascading`)
	reads := regexp.MustCompile(`QueryContext|QueryRowContext|SELECT |\) (Active|Count|Find|Get|Has|List|Load|Lookup|Read|Resolve)`)
	flushes := regexp.MustCompile(`\b(flushed|flushCommits)\(ctx, `)
	seen, flushing := map[string]bool{}, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range method.FindAllStringSubmatch(string(src), -1) {
			// In the access files everything counts that is not plainly a
			// read, because a write through a helper shows no statement here.
			access := accessFiles.MatchString(f) && (writes.MatchString(m[0]) || !reads.MatchString(m[0]))
			if !access && !takesAway.MatchString(m[2]) {
				continue
			}
			name := m[1] + "." + m[2]
			_, exempt := notFlushed[name]
			seen[name] = true
			switch does := flushes.MatchString(m[0]); {
			case does && exempt:
				t.Errorf("%s: %s flushes; take it off notFlushed", f, name)
			case does:
				flushing++
			case !exempt:
				t.Errorf("%s: %s does not flush its commit: return flushed(ctx, r.db, err), or give the reason in notFlushed", f, name)
			}
		}
	}
	for name := range notFlushed {
		if !seen[name] {
			t.Errorf("notFlushed names %s, which is not there any more", name)
		}
	}
	t.Logf("examined %d methods: %d flush, %d do not", len(seen), flushing, len(notFlushed))
	if flushing < 75 {
		t.Errorf("only %d writes flush; the search has lost some", flushing)
	}
}
