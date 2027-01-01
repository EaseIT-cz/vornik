package brokerschedule

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/approval"
	"vornik.io/vornik/internal/registry"
)

// KeyDoc is a schedule a broker key proposes (agent-administered design
// §17.8, GitHub #1155). Its canonical bytes are what the person is shown,
// what they approve, what is stored and what a fire reads.
type KeyDoc struct {
	Kind       string          `json:"kind"`
	ScheduleID string          `json:"schedule_id"`
	APIKeyID   string          `json:"api_key_id"`
	KeyName    string          `json:"key_name"`
	ProjectID  string          `json:"project_id"`
	WorkflowID string          `json:"workflow"`
	Cron       string          `json:"cron"`
	Timezone   string          `json:"timezone"`
	Inputs     json.RawMessage `json:"inputs"`
	Until      *time.Time      `json:"until,omitempty"`
	NotifyURL  string          `json:"notify_url,omitempty"`
	// Replaces is the schedule that stops when this one is approved, and
	// ReplacesText what it was, in words.
	Replaces     string `json:"replaces,omitempty"`
	ReplacesText string `json:"replaces_text,omitempty"`
}

// StoppedByEnd is the stopped_by of a schedule whose end passed.
const StoppedByEnd = "end"

// ErrDocChanged reports that a stored document does not hash to the approved value.
var ErrDocChanged = errors.New("the stored schedule is not the one that was approved")

// Canonical is the document's canonical bytes and their hash.
func (d KeyDoc) Canonical() ([]byte, string, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, "", err
	}
	canon, err := approval.Canonical(raw)
	if err != nil {
		return nil, "", err
	}
	sum, err := approval.CanonicalSHA256(canon)
	return canon, sum, err
}

// ParseKeyDoc reads a document that must hash to sha.
func ParseKeyDoc(raw []byte, sha string) (KeyDoc, error) {
	var d KeyDoc
	sum, err := approval.CanonicalSHA256(raw)
	if err != nil || sum != sha {
		return d, ErrDocChanged
	}
	return d, json.Unmarshal(raw, &d)
}

// Schedule is the document as a workflow's schedule.
func (d KeyDoc) Schedule() (*registry.BrokerSchedule, error) {
	inputs := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(d.Inputs))
	dec.UseNumber()
	if err := dec.Decode(&inputs); err != nil || inputs == nil {
		return nil, errors.New("inputs must be a JSON object")
	}
	s := &registry.BrokerSchedule{Cron: d.Cron, Timezone: d.Timezone, Inputs: inputs}
	if d.NotifyURL != "" {
		s.Notify = &registry.ScheduleNotify{URL: d.NotifyURL}
	}
	return s, nil
}

// Blocked wraps ErrBlocked with why.
func Blocked(why string) error { return fmt.Errorf("%w: %s", ErrBlocked, why) }
