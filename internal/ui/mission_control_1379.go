package ui

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/api"
)

// What mission control shows of the daemon, and the choice of a model (GitHub
// #1379; missions design 10.31).

// MissionDaemon is what the mission pages read from the daemon's own settings.
// Nothing here can be changed on a page.
type MissionDaemon struct {
	ChatModel       string // what a mission without a model uses
	IncludeSubtasks bool   // taint_lineage.include_subtasks, for every project
	// Models are those a person can choose; nothing when no provider lists any.
	Models func(ctx context.Context) []MissionModel
	// Messages is where a project's messages go: the channel, "" for none, and
	// the conversations or the address.
	Messages func(ctx context.Context, projectID string) (channel string, to []string)
}

// WithMissionDaemon wires the daemon's side of the mission pages.
func WithMissionDaemon(d MissionDaemon) ServerOption {
	return func(s *Server) { s.missionDaemon = d }
}

// MissionModel is one model to choose, with its price for a million tokens.
type MissionModel struct {
	ID         string
	Priced     bool
	In, Out    float64
	SelfHosted bool // nobody bills the price
}

// Label is the model with what it costs.
func (m MissionModel) Label() string {
	if !m.Priced {
		return m.ID + ": no price set"
	}
	usd := func(v float64) string { return "$" + strconv.FormatFloat(v, 'f', -1, 64) }
	text := m.ID + ": " + usd(m.In) + " in, " + usd(m.Out) + " out"
	if m.SelfHosted {
		text += ", self-hosted"
	}
	return text
}

// ownModel is the choice to type a model's name. No model has this name.
const ownModel = "?"

// missionPick is the choice of a model in a form: a list, and a text field for
// another name. Without a list only the text field.
type missionPick struct {
	Field, Label, Hint string
	None               string // the choice of no name
	Value              string
	Models             []MissionModel
}

// Own reports that the value is a name the list does not have.
func (p missionPick) Own() bool {
	for _, m := range p.Models {
		if m.ID == p.Value {
			return false
		}
	}
	return p.Value != ""
}

func (s *Server) missionModels(r *http.Request) []MissionModel {
	if s.missionDaemon.Models == nil {
		return nil
	}
	return s.missionDaemon.Models(r.Context())
}

func (s *Server) pickMissionModel(models []MissionModel, value string) missionPick {
	none := "The model chat uses"
	if chat := s.missionDaemon.ChatModel; chat != "" {
		none += ": " + chat
	}
	return missionPick{Field: "model", Label: "Model", None: none, Value: value, Models: models}
}

// pickedModel is what a missionPick of the form says.
func pickedModel(form url.Values, field string) string {
	if form.Has(field+"_pick") && form.Get(field+"_pick") != ownModel {
		return strings.TrimSpace(form.Get(field + "_pick"))
	}
	return strings.TrimSpace(form.Get(field))
}

// missionMessages is where a project's messages go now, in words.
func (s *Server) missionMessages(ctx context.Context, projectID string) string {
	channel, to := "", []string(nil)
	if s.missionDaemon.Messages != nil {
		channel, to = s.missionDaemon.Messages(ctx, projectID)
	}
	if channel == "" {
		return "Nowhere: no channel is set. They stand in the console only."
	}
	name := cmp.Or(map[string]string{"telegram": "Telegram", "slack": "Slack", "email": "E-mail"}[channel], channel)
	if len(to) == 0 {
		return name + ", but nobody can be reached there for this project. They stand in the console only."
	}
	return name + ": " + strings.Join(to, ", ")
}

// mayUseMissions: missions run and this person may use them.
func (s *Server) mayUseMissions(r *http.Request) bool {
	return s.missions != nil && api.MissionAccess(r, s.isAdminKeyForSurface) == 0
}
