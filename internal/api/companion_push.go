package api

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"vornik.io/vornik/internal/httpx/urlhost"

	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// Companion completion push — broker write-actions design §7a. delegate
// accepts notify {url, token}; the pusher loop (internal/companionpush)
// sends {task_id, state} and action states to it. Pushes are hints: they
// carry ids and closed states only, and status stays authoritative.

// companionNotify is delegate's optional notify argument.
type companionNotify struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// WithCompanionPushConfigs wires the push-config store. Wire it only where
// the companion pusher runs; companion-push is advertised exactly then.
func WithCompanionPushConfigs(r persistence.A2APushConfigRepository) ServerOption {
	return func(srv *Server) { srv.companionPushConfigs = r }
}

// checkCompanionNotify validates notify before any task is created. A
// refusal names the rule, never echoes the token.
func (s *Server) checkCompanionNotify(key *persistence.APIKey, n *companionNotify) error {
	if n == nil {
		return nil
	}
	if s.companionPushConfigs == nil {
		return fmt.Errorf("NOTIFY_REJECTED: this daemon does not push (capability companion-push is off); poll result instead")
	}
	allowed := s.companionPushAllowed(key.ProjectID)
	if err := companionpush.ValidateNotifyURL(n.URL, allowed); err != nil {
		return fmt.Errorf("NOTIFY_REJECTED: %s", err.Error())
	}
	if err := companionpush.ValidateNotifyToken(n.Token); err != nil {
		return fmt.Errorf("NOTIFY_REJECTED: %s", err.Error())
	}
	return nil
}

// registerCompanionPush stores notify for a created task. The task exists
// either way, so a store failure is reported in the response, not as an
// error: the agent then polls.
func (s *Server) registerCompanionPush(ctx context.Context, taskID string, n *companionNotify) string {
	err := s.companionPushConfigs.Set(ctx, persistence.A2APushConfig{
		TaskID: taskID, URL: strings.TrimSpace(n.URL), Token: n.Token,
	})
	if err != nil {
		s.logger.Warn().Err(err).Str("task_id", taskID).Msg("companion push: config not stored; the client must poll")
		return "not_registered"
	}
	return "registered"
}

// WithScheduleSecrets wires the secret source a schedule's push token is
// resolved from at fire (GitHub #1114 part 3). It is called per fire, so a
// secret set after start is seen.
func WithScheduleSecrets(src func() mcpauth.SecretSource) ServerOption {
	return func(srv *Server) { srv.scheduleSecrets = src }
}

// registerSchedulePush registers a scheduled run's push target from its
// schedule's notify (GitHub #1114 part 3; push design, amendment
// 2026-12-15, change 3). It never fails the run: a target that cannot be
// used registers nothing, a token that cannot be used registers the target
// without one, and each case is logged with a class and the reference,
// never a value.
func (s *Server) registerSchedulePush(ctx context.Context, taskID string, project *registry.Project, n *registry.ScheduleNotify) {
	if n == nil {
		return
	}
	// The host only: a notify URL can carry a secret in its path or query
	// (GitHub #1150 B1-F3).
	log := s.logger.Warn().Str("task_id", taskID).Str("host", urlhost.Of(n.URL))
	if s.companionPushConfigs == nil {
		log.Str("class", "push_off").Msg("schedule push: this daemon does not push; the run is not pushed")
		return
	}
	if err := companionpush.ValidateNotifyURL(n.URL, project.CompanionPushAllowed()); err != nil {
		log.Str("class", "url_refused").Msg("schedule push: the URL is outside the project's companion_push reach; the run is not pushed")
		return
	}
	token := ""
	if ref := strings.TrimSpace(n.TokenFrom); ref != "" {
		name, _ := mcpauth.ParseSecretRef(ref)
		switch {
		case !containsString(trimmedAll(project.Permissions.Secrets), name):
			log.Str("class", "not_granted").Str("token_from", ref).Msg("schedule push: the token is not in the project's permissions.secrets; pushing without a bearer")
		case !companionpush.MaySendBearer(n.URL):
			log.Str("class", "not_https").Str("token_from", ref).Msg("schedule push: the URL is not https; pushing without a bearer, define the schedule again with an https address")
		case s.scheduleSecrets == nil:
			log.Str("class", "unset").Str("token_from", ref).Msg("schedule push: no secret source; pushing without a bearer")
		default:
			v, ok := s.scheduleSecrets().Get(name)
			switch {
			case !ok:
				log.Str("class", "unset").Str("token_from", ref).Msg("schedule push: the token is not set (or could not be read); pushing without a bearer")
			case companionpush.ValidateNotifyToken(v) != nil:
				log.Str("class", "invalid").Str("token_from", ref).Msg("schedule push: the token is not a valid bearer; pushing without one")
			default:
				token = v
			}
		}
	}
	if err := s.companionPushConfigs.Set(ctx, persistence.A2APushConfig{TaskID: taskID, URL: strings.TrimSpace(n.URL), Token: token}); err != nil {
		s.logger.Warn().Err(err).Str("task_id", taskID).Msg("schedule push: config not stored; the run is not pushed")
	}
}

func trimmedAll(list []string) []string {
	out := make([]string, len(list))
	for i, x := range list {
		out[i] = strings.TrimSpace(x)
	}
	return out
}

func (s *Server) companionPushAllowed(projectID string) []netip.Prefix {
	if s.projectRegistry == nil {
		return nil
	}
	return s.projectRegistry.GetProject(projectID).CompanionPushAllowed()
}
