package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1041: model_limits.<model>.sampling parses, and the loader refuses
// a value outside its field's range, naming the key.
func TestModelSampling_ParseAndRanges_1041(t *testing.T) {
	var lim ModelLimitConfig
	if err := yaml.Unmarshal([]byte("sampling:\n  temperature: 0\n  top_p: 0.8\n  top_k: 20\n  presence_penalty: 0\n"), &lim); err != nil {
		t.Fatal(err)
	}
	s := lim.Sampling
	if s.Temperature == nil || *s.Temperature != 0 || *s.TopP != 0.8 || *s.TopK != 20 || *s.PresencePenalty != 0 || s.MinP != nil {
		t.Fatalf("parsed sampling: %+v", s)
	}
	if s.IsZero() || !(SamplingConfig{}).IsZero() {
		t.Fatal("IsZero")
	}
	f := func(v float64) *float64 { return &v }
	k := 0
	for _, tc := range []struct {
		s    SamplingConfig
		want string
	}{
		{SamplingConfig{Temperature: f(2.1)}, "temperature"},
		{SamplingConfig{TopP: f(-0.1)}, "top_p"},
		{SamplingConfig{MinP: f(1.5)}, "min_p"},
		{SamplingConfig{PresencePenalty: f(-3)}, "presence_penalty"},
		{SamplingConfig{FrequencyPenalty: f(2.5)}, "frequency_penalty"},
		{SamplingConfig{RepetitionPenalty: f(0)}, "repetition_penalty"},
		{SamplingConfig{TopK: &k}, "top_k"},
	} {
		c := &Config{}
		c.Runtime.AgentLLM.ModelLimits = map[string]ModelLimitConfig{"m": {Sampling: tc.s}}
		err := c.validateModelSampling()
		if err == nil || !strings.Contains(err.Error(), "model_limits.m.sampling."+tc.want) {
			t.Errorf("%+v: got %v, want a refusal naming %s", tc.s, err, tc.want)
		}
	}
	c := &Config{}
	one := 1
	c.Runtime.AgentLLM.ModelLimits = map[string]ModelLimitConfig{
		"m": {Sampling: SamplingConfig{Temperature: f(0), TopP: f(1), RepetitionPenalty: f(1), TopK: &one}},
		"n": {Sampling: SamplingConfig{Temperature: f(2), PresencePenalty: f(-2), FrequencyPenalty: f(2), MinP: f(0)}},
	}
	if err := c.validateModelSampling(); err != nil {
		t.Errorf("edge values must pass: %v", err)
	}
}
