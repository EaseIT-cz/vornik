package service

// The healing comparison window's adapter — config-assistant design §6.3.4
// step 1, plan §10 (WP9).
//
// The api package wants a proposal; the engine returns a *configassist.Result
// carrying a proposal, a refusal or neither. Adapting HERE keeps the api
// package free of configassist (it already avoids importing it for the
// operator entrypoints) and keeps the engine free of the api package's
// interface shape.

import (
	"context"
	"fmt"

	"vornik.io/vornik/internal/configassist"
	"vornik.io/vornik/internal/persistence"
)

type healingComparisonAdapter struct{ engine healingEngine }

// healingEngine is the one engine method the adapter calls; *configassist.Engine
// satisfies it, and the adapter test captures the request through it (GitHub
// #930: a field the adapter forgot to copy would never reach the model).
type healingEngine interface {
	ProposeForHealing(ctx context.Context, req configassist.HealingRequest) (*configassist.Result, error)
}

// ProposeForHealing runs the system entrypoint and unwraps the outcome.
//
// A REFUSAL IS AN ERROR HERE, deliberately. The comparison window counts
// agreements between two paths that both produced something; a refusal is
// neither agreement nor disagreement, and returning it as a nil proposal with
// a nil error would let the caller treat "the assistant declined" as "the
// assistant agreed to nothing" — which is how a window closes on a criterion
// nobody actually met.
func (a *healingComparisonAdapter) ProposeForHealing(ctx context.Context, req configassist.HealingRequest) (*persistence.ControlPlaneProposal, error) {
	if a == nil || a.engine == nil {
		return nil, fmt.Errorf("configassist: engine not wired")
	}
	// The request passes through whole, so no field the producer sets can be
	// lost here (review a0da F1); the adapter only adds Shadow.
	//
	// SHADOW: the engine must not file a control-plane proposal of its own.
	// This adapter used to file a real, actionable proposal the bridge could
	// then reject and leave behind, approvable through the ordinary workflow
	// with none of the healing-trial provenance a system repair carries
	// (audit 2026-09-15 CA-15). The producer files the healing proposal.
	req.Shadow = true
	res, err := a.engine.ProposeForHealing(ctx, req)
	if err != nil {
		return nil, err
	}
	switch {
	case res == nil:
		return nil, fmt.Errorf("configassist: healing produced no result")
	case res.Refusal != nil:
		return nil, &configassist.RefusalError{Refusal: *res.Refusal}
	case res.Proposal == nil:
		return nil, fmt.Errorf("configassist: healing filed nothing and refused nothing")
	}
	return res.Proposal, nil
}
