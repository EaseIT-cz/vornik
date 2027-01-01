package approverdevice

import (
	"context"
	"errors"
	"net/http"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Preview: one run of a workflow that waits for approval, started and read on
// its request page (design part 09, correction 2026-12-25, GitHub #992). It is
// not a decision: these routes call neither Decide nor any effect.

// PreviewView is what the request page shows about a preview.
type PreviewView struct {
	// Offer: the start button is shown. Otherwise State or Unavailable is set.
	Offer bool
	// Unavailable says why this request has no preview.
	Unavailable string
	// Destinations are the model hosts the text goes to, and CapUSD and
	// Minutes the limits, for the text above the button.
	Destinations []string
	CapUSD       string
	Minutes      int

	State     string // one of persistence.WorkflowPreview*, "" before a start
	Gone      bool   // it ended, and its result is no longer held
	Why       string // why it stopped or failed
	StartedAt *time.Time
	CostUSD   string
	Inputs    string
	Steps     []PreviewStep
	Reads     []PreviewRead
	MoreReads int
	Answer    string
	// NoAnswer says why there is no answer.
	NoAnswer  string
	Proposals []PreviewProposal
}

// Running reports whether the run goes on.
func (v PreviewView) Running() bool { return v.State == persistence.WorkflowPreviewRunning }

// PreviewStep is one step the run finished.
type PreviewStep struct{ Name, Role, Outcome string }

// PreviewRead is one call a role made to a connected service.
type PreviewRead struct{ Tool, Host, Args, Outcome string }

// PreviewProposal is one write the workflow would have asked for.
type PreviewProposal struct{ Action, Args, Status string }

// ErrPreviewRefused wraps a refusal whose text is for the person.
var ErrPreviewRefused = errors.New("no preview")

// PreviewPages backs the panel.
type PreviewPages interface {
	// View returns nil for a request that has no workflow to preview.
	View(ctx context.Context, r persistence.AgentApprovalRequestRow) *PreviewView
	// Start runs it, on behalf of the device. An ErrPreviewRefused's reason is
	// shown.
	Start(ctx context.Context, r persistence.AgentApprovalRequestRow, deviceID string) error
}

// SetPreviewPages installs the backend; nil: no request offers a preview.
func (s *Service) SetPreviewPages(p PreviewPages) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.previews = p
}

func (s *Service) previewPages() PreviewPages {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.previews
}

// startPreview serves POST /ui/approve/<request>/preview. RequireDevice has
// already checked the device and the origin. The form names the hash of the
// request the person looked at.
func (s *Service) startPreview(w http.ResponseWriter, r *http.Request, id string) {
	p := s.previewPages()
	if p == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		s.renderStatus(w, http.StatusBadRequest, "Not started", "Reload the page and try again.")
		return
	}
	req, err := s.Request(r.Context(), id)
	if errors.Is(err, persistence.ErrNotFound) {
		s.renderStatus(w, http.StatusNotFound, "Not found", "There is no such request.")
		return
	}
	if err != nil {
		s.renderStatus(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	if req.Status != persistence.ApprovalPending || !s.now().Before(req.ExpiresAt) || r.PostFormValue("rendered_sha256") != req.RenderedSHA256 {
		s.renderStatus(w, http.StatusConflict, "Not started", "This request changed or was decided. Reload the page.")
		return
	}
	d, _ := FromRequest(r)
	switch err := p.Start(r.Context(), *req, d.ID); {
	case errors.Is(err, ErrPreviewRefused):
		s.render(w, http.StatusConflict, "request.html", s.requestDataCtx(r.Context(), req, err.Error()))
	case err != nil:
		s.renderStatus(w, http.StatusInternalServerError, "Something went wrong", "The preview did not start. Try again in a moment.")
	default:
		http.Redirect(w, r, "/ui/approve/"+id, http.StatusSeeOther)
	}
}
