package api

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #1272: the check examined 11 fixed settings; 20 that name a model
// escaped it, and its ratchet read one source file. Now the settings are read
// from the config's structure. This fills every setting and compares what the
// check examines with every key that has "model" in its last part: a new one is
// examined, or is listed here with the reason it needs no price.
func TestPricingCoverage_NoUncheckedModelField(t *testing.T) {
	exempt := map[string]string{
		"voice.stt.model":                      "a path to a whisper.cpp model file",
		"extractors.audio.model_path":          "a local whisper model file run in the sandbox",
		"chat.model_capabilities":              "keyed by model; the model is examined where it is used",
		"chat.optional_work.disabled_models":   "models whose optional calls are refused: no call, no price",
		"hosting.model_hosts":                  "host names, not models",
		"doctor.thresholds.model_failure_rate": "a threshold",
		"doctor.thresholds.model_min_samples":  "a threshold",
	}
	cfg := &config.Config{}
	fillStrings(reflect.ValueOf(cfg).Elem(), 0)
	element := regexp.MustCompile(`\[0\]|\.element\b`)
	examined := map[string]bool{}
	for key, model := range modelSettings(cfg) {
		if model == "" {
			t.Errorf("%s has no value although every setting is filled", key)
		}
		examined[element.ReplaceAllString(key, "")] = true
	}
	declared := 0
	config.WalkKeys(reflect.ValueOf(cfg), true, func(key string, _ reflect.StructField, _ reflect.Value) {
		if !strings.Contains(key[strings.LastIndex(key, ".")+1:], "model") {
			return
		}
		declared++
		_, listed := exempt[key]
		if seen := examined[strings.ReplaceAll(key, config.ElementMarker, "")]; seen == listed {
			t.Errorf("%s: examined = %v, exempt = %v; one of them must be true", key, seen, listed)
		}
	})
	if declared < 30 {
		t.Fatalf("saw only %d settings that name a model; the walk is broken", declared)
	}
}

// fillStrings sets every string below v to "m" and gives every list and map
// one element, keyed "element".
func fillStrings(v reflect.Value, depth int) {
	if depth > 12 || !v.CanSet() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("m")
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillStrings(v.Elem(), depth+1)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			fillStrings(v.Field(i), depth+1)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillStrings(v.Index(0), depth+1)
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return
		}
		e := reflect.New(v.Type().Elem()).Elem()
		fillStrings(e, depth+1)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(reflect.ValueOf("element").Convert(v.Type().Key()), e)
	}
}
