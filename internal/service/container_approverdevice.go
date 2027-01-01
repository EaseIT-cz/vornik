package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/ui"
	"vornik.io/vornik/internal/webpush"
)

// Agent-administered Vornik design §9: approver devices, the pairing page and
// the approval pages.

// approverDeviceService builds the service once. Nil when the repository is
// absent. The push goes through the operator alert channel (§9.3); without
// one, approvals still work from the page and the doctor says so.
func (c *Container) approverDeviceService() *approverdevice.Service {
	c.approverDevicesOnce.Do(func() {
		if c.repos == nil || c.repos.ApproverDevices == nil {
			return
		}
		opts := []approverdevice.Option{}
		if c.Config != nil {
			opts = append(opts, approverdevice.WithOrigin(c.Config.PublicOrigin()))
		}
		if alert := c.OperatorAlerter(); alert != nil && c.Config.OperatorAlertActive() {
			opts = append(opts, approverdevice.WithNotifier(alert.NotifyOperator))
		}
		if c.Config != nil {
			opts = append(opts, approverdevice.WithNotifyChannel(c.Config.SteeringOperatorAlert.Channel, c.Config.OperatorAlertActive()))
		}
		// Hermes approval transport design §8: vornik_host_approvals_total,
		// attached to the registry in initHTTPServer.
		if c.hostApprovalMetrics == nil {
			c.hostApprovalMetrics = approverdevice.NewHostActionMetrics()
		}
		opts = append(opts, approverdevice.WithHostActionRecorder(c.hostApprovalMetrics.Record))
		// vornik_approver_https_required_total, attached in initHTTPServer
		// (design §9.2, T12).
		if c.approverHTTPSMetrics == nil {
			c.approverHTTPSMetrics = approverdevice.NewHTTPSRefusalMetrics()
		}
		opts = append(opts, approverdevice.WithHTTPSRefusalRecorder(c.approverHTTPSMetrics.Record))
		// Web Push to the devices (GitHub #163, design part 09 §9.3a):
		// on when the secret store gives a VAPID key and the public origin
		// is https.
		if sender := c.approverPushSender(); sender != nil {
			if pr, ok := c.repos.ApproverDevices.(persistence.ApproverPushRepository); ok {
				if c.approverPushMetrics == nil {
					c.approverPushMetrics = approverdevice.NewPushMetrics()
				}
				opts = append(opts, approverdevice.WithWebPush(pr, sender),
					approverdevice.WithPushOutcomeRecorder(c.approverPushMetrics.Record))
			}
		}
		svc := approverdevice.New(c.repos.ApproverDevices, opts...)
		svc.RegisterEffect(persistence.ApprovalKindMemoryRetention, c.applyMemoryRetention)
		// The interrupted-config-apply card (config-apply journal design
		// §13.3, GitHub #302).
		c.registerJournalCards(svc)
		svc.RegisterDescriber(persistence.ApprovalKindMemoryRetention, describeMemoryRetention)
		// A host action's page leads with its §18.7 phrase at High (design
		// §4.1). Registered here, not with the agent admin verbs: the
		// approvals arrive whether or not the admin templates are installed.
		svc.RegisterDescriber(persistence.ApprovalKindHostAction, describeHostAction)
		// Schedules a broker key proposed (GitHub #1155; design §17.8).
		if c.repos.BrokerKeySchedules != nil {
			svc.RegisterEffect(persistence.ApprovalKindBrokerSchedule, c.applyKeySchedule)
			svc.RegisterDescriber(persistence.ApprovalKindBrokerSchedule, c.describeKeySchedule)
			svc.RegisterWithdrawable(persistence.ApprovalKindBrokerSchedule)
			svc.SetSchedulePages(keySchedulePages{c: c})
		}
		// Standing grants (broker write-actions design, tier 2): the offer
		// under an eligible write's Approve, and the Standing approvals
		// page. Both read the container at call time.
		svc.RegisterGrantOffer(persistence.ApprovalKindBrokerAction, c.grantOfferFor)
		svc.SetStandingPages(c.standingDevicePages())
		// A device removal records itself (design part 09 §9.2e, #489).
		if c.repos.AdminAudit != nil {
			svc.SetAudit(c.repos.AdminAudit)
		}
		// The memory page (LLD 22, "Memory the user can see", GitHub #119
		// item 6). The view reads the memory subsystem at call time.
		if v := c.approverMemoryView(); v != nil {
			svc.SetMemoryView(v)
		}
		// Read-only connectors the person installs (GitHub #314; agent-
		// administered design §19.14.8 item 7). Resolved per call, as the
		// assistants pages are.
		if c.agentAdminWireable() {
			svc.SetConnectorPages(lazyConnectorPages{c: c})
			// A preview of a workflow that waits for approval (GitHub #992).
			svc.SetPreviewPages(c.workflowPreviews())
			svc.RegisterTerminalObserver(persistence.ApprovalKindWideningChange, c.workflowPreviews().requestEnded)
		}
		// Agent read tools suspended because their server now says they
		// change things (agent-administered design §6.5 item 6, GitHub
		// #413), read from the live MCP manager per page view.
		svc.SetWithheldTools(c.agentWithheldToolLines)
		c.approverDevices = svc
	})
	return c.approverDevices
}

// describeHostAction is every host action's plain view (design §4.1).
func describeHostAction(persistence.AgentApprovalRequestRow) *approverdevice.Description {
	p := agentadmin.ExplainHostAction()
	return &approverdevice.Description{Summary: p.Summary, Level: p.Level, Reasons: p.Reasons}
}

// mountApproverDevicePages mounts the device routes on the OUTER mux, ahead
// of /ui/, so they never pass AuthMiddleware and no other credential is
// consulted (plan "Mounting decision"). The per-IP backstop wraps them
// outside RequireDevice (plan amendment 2), with the same limiter instance
// and budget as the main router.
func (c *Container) mountApproverDevicePages(mux *http.ServeMux) {
	svc := c.approverDeviceService()
	if svc == nil {
		return
	}
	var perIP func(http.Handler) http.Handler
	if c.Config != nil {
		perIP = api.PerIPLimit(c.perIPLimiter, c.rateLimitMetrics,
			c.Config.API.RateLimit.PerIP.RPS, c.Config.API.RateLimit.PerIP.Burst)
	}
	// The agent admin service registers what an approval does. It is built on
	// first use, so without this a restarted daemon refused every request an
	// assistant had filed before the restart. The limit comes first: while the
	// templates are missing, each build reads the disk.
	h := svc.Handler(func(pages http.Handler) http.Handler {
		built := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c.agentAdmin()
			pages.ServeHTTP(w, r)
		})
		if perIP == nil {
			return built
		}
		return perIP(built)
	})
	for _, p := range approverdevice.MountPrefixes {
		mux.Handle(p, h)
	}
	c.Logger.Info().Strs("paths", approverdevice.MountPrefixes).Bool("push", svc.PushConfigured()).
		Msg("approver device pages mounted outside AuthMiddleware")
}

// startApproverDeviceTicker runs the once-a-minute housekeeping: expire
// pending requests (§12) and re-apply approved effects (plan amendment 4).
func (c *Container) startApproverDeviceTicker(ctx context.Context) {
	svc := c.approverDeviceService()
	if svc == nil {
		return
	}
	c.agentAdmin() // registers the effects the ticker re-applies
	go svc.Run(ctx, time.Minute, func(err error) {
		c.Logger.Warn().Err(err).Msg("approver device housekeeping")
	})
}

// approverPushSender builds the Web Push sender from the secret store's
// VAPID seed (design part 09 §9.3a B.2), with the public origin as the
// contact. Nil, and Web Push off, without a store, a key or an https origin:
// a browser offers push only to a secure page, and the approval pages
// require HTTPS (§9.2, T12).
func (c *Container) approverPushSender() *webpush.Sender {
	if c.Config == nil {
		return nil
	}
	origin := c.Config.PublicOrigin()
	if !strings.HasPrefix(origin, "https://") {
		return nil
	}
	c.ensureSecretStore()
	c.secretStoreMu.Lock()
	st := c.secretStore
	c.secretStoreMu.Unlock()
	if st == nil {
		c.Logger.Info().Msg("approver web push is off: no secret store key")
		return nil
	}
	seed, err := st.ApproverPushVAPIDSeed()
	if err != nil {
		c.Logger.Warn().Err(err).Msg("approver web push is off: the VAPID key could not be derived")
		return nil
	}
	key, err := webpush.KeyFromSeed(seed)
	if err != nil {
		c.Logger.Warn().Err(err).Msg("approver web push is off: the VAPID key could not be derived")
		return nil
	}
	return webpush.NewSender(webpush.NewVAPID(key, strings.TrimRight(origin, "/")))
}

// approverNoticeActions adapts the approver-device service to the console
// inbox's #806 writes. A card that no longer applies maps to
// ui.ErrNotChangeable (409).
func (c *Container) approverNoticeActions() *ui.ApproverNoticeActions {
	notChangeable := func(err error) error {
		if errors.Is(err, persistence.ErrApprovalNoTransition) || errors.Is(err, persistence.ErrNotFound) || errors.Is(err, approverdevice.ErrUnknownNotice) {
			return ui.ErrNotChangeable
		}
		return err
	}
	return &ui.ApproverNoticeActions{
		Notices: func(ctx context.Context) []ui.NoticeCard {
			var out []ui.NoticeCard
			for _, n := range c.approverDeviceService().Notices(ctx) {
				out = append(out, ui.NoticeCard{Key: n.Key, Text: n.Text})
			}
			return out
		},
		Acknowledge: func(ctx context.Context, key, actor string) error {
			return notChangeable(c.approverDeviceService().AcknowledgeNotice(ctx, key, actor))
		},
		Dismiss: func(ctx context.Context, id, actor string) error {
			return notChangeable(c.approverDeviceService().DismissApplyFailed(ctx, id, actor))
		},
	}
}
