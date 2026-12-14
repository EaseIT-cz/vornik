package config

import (
	"fmt"
	"sort"
)

// SamplingConfig is a model's sampling settings, sent on every
// OpenAI-compatible request to it unless the request sets the field itself
// (reasoning-control design, amendment 2026-12-06, GitHub #1041). Each field
// is optional; an absent one is not sent.
type SamplingConfig struct {
	Temperature       *float64 `yaml:"temperature" doc:"0 to 2."`
	TopP              *float64 `yaml:"top_p" doc:"0 to 1."`
	TopK              *int     `yaml:"top_k" doc:"At least 1. Not an OpenAI field: for engines that read it (llama.cpp, vLLM)."`
	MinP              *float64 `yaml:"min_p" doc:"0 to 1. Not an OpenAI field."`
	PresencePenalty   *float64 `yaml:"presence_penalty" doc:"-2 to 2."`
	FrequencyPenalty  *float64 `yaml:"frequency_penalty" doc:"-2 to 2."`
	RepetitionPenalty *float64 `yaml:"repetition_penalty" doc:"Above 0, at most 2; 1.0 is neutral. Not an OpenAI field."`
}

// IsZero reports whether no sampling field is set.
func (s SamplingConfig) IsZero() bool { return s == SamplingConfig{} }

// validate refuses a value outside its field's range, naming the key.
func (s SamplingConfig) validate(prefix string) error {
	inRange := func(name string, v *float64, lo, hi float64, loOpen bool) error {
		if v == nil {
			return nil
		}
		if *v > hi || *v < lo || (loOpen && *v == lo) {
			return fmt.Errorf("%s.%s: %v is out of range", prefix, name, *v)
		}
		return nil
	}
	for _, err := range []error{
		inRange("temperature", s.Temperature, 0, 2, false),
		inRange("top_p", s.TopP, 0, 1, false),
		inRange("min_p", s.MinP, 0, 1, false),
		inRange("presence_penalty", s.PresencePenalty, -2, 2, false),
		inRange("frequency_penalty", s.FrequencyPenalty, -2, 2, false),
		inRange("repetition_penalty", s.RepetitionPenalty, 0, 2, true),
	} {
		if err != nil {
			return err
		}
	}
	if s.TopK != nil && *s.TopK < 1 {
		return fmt.Errorf("%s.top_k: %d is out of range (at least 1)", prefix, *s.TopK)
	}
	return nil
}

// validateModelSampling checks every model's sampling block, in model order
// so the first error is stable.
func (c *Config) validateModelSampling() error {
	limits := c.Runtime.AgentLLM.ModelLimits
	models := make([]string, 0, len(limits))
	for m := range limits {
		models = append(models, m)
	}
	sort.Strings(models)
	for _, m := range models {
		if err := limits[m].Sampling.validate("runtime.agent_llm.model_limits." + m + ".sampling"); err != nil {
			return err
		}
	}
	return nil
}
