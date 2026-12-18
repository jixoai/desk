package macro

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func validDraft() map[string]any {
	return map[string]any{
		"schemaVersion": 1,
		"name":          "search.send",
		"description":   "search and send a message",
		"params": map[string]any{
			"query": map[string]any{
				"type": "string", "required": true, "minLength": 1, "maxLength": 100,
			},
			"target": map[string]any{
				"type": "bbox", "default": map[string]any{"x": 0.1, "y": 0.1, "w": 0.2, "h": 0.05},
			},
		},
		"preconditions": []any{
			map[string]any{"kind": "window", "field": "title_contains", "value": "Fake"},
		},
		"steps": []any{
			map[string]any{"kind": "action", "action": map[string]any{
				"type": "click", "target": map[string]any{"kind": "param", "param": "target"},
			}},
			map[string]any{"kind": "action", "action": map[string]any{
				"type": "type_text", "text_param": "query",
			}},
			map[string]any{"kind": "action", "action": map[string]any{
				"type": "press", "keys": []any{"enter"},
			}},
			map[string]any{"kind": "wait", "wait_ms": 10},
			map[string]any{"kind": "wait_until", "timeout_ms": 500, "poll_ms": 50, "condition": map[string]any{
				"kind": "pixel_changed",
				"bbox": map[string]any{"kind": "normalized", "x": 0.0, "y": 0.0, "w": 1.0, "h": 1.0},
			}},
		},
		"postconditions": []any{
			map[string]any{"kind": "pixel_changed", "bbox": map[string]any{
				"kind": "normalized", "x": 0.0, "y": 0.0, "w": 1.0, "h": 1.0,
			}},
		},
	}
}

func encodeDraft(t *testing.T, draft map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseDraftAcceptsParameterizedRecipe(t *testing.T) {
	document, err := ParseDraft(encodeDraft(t, validDraft()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if document.Name != "search.send" || len(document.Steps) != 5 {
		t.Fatalf("unexpected document: %+v", document)
	}
	if document.Params["query"].Required != true {
		t.Fatalf("query param = %+v", document.Params["query"])
	}
}

func TestParseDraftRejectsUnknownFields(t *testing.T) {
	draft := validDraft()
	draft["recorded"] = true
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("unknown top-level field must be rejected")
	}

	draft = validDraft()
	steps := draft["steps"].([]any)
	action := steps[0].(map[string]any)["action"].(map[string]any)
	action["absolute"] = true
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("unknown action field must be rejected")
	}
}

func TestParseDraftRejectsBlindCoordinates(t *testing.T) {
	draft := validDraft()
	steps := draft["steps"].([]any)
	action := steps[0].(map[string]any)["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "normalized", "space": "pixels", "x": 100, "y": 200, "w": 50, "h": 20}
	_, err := ParseDraft(encodeDraft(t, draft))
	if err == nil || !strings.Contains(err.Error(), "absolute pixel") {
		t.Fatalf("pixel target error = %v", err)
	}

	draft = validDraft()
	steps = draft["steps"].([]any)
	action = steps[0].(map[string]any)["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "absolute", "x": 100, "y": 200}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("absolute target kind must be rejected")
	}

	draft = validDraft()
	steps = draft["steps"].([]any)
	action = steps[0].(map[string]any)["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "normalized", "x": 1.2, "y": 0.1}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("out-of-range normalized coordinates must be rejected")
	}
}

func TestResolveParameters(t *testing.T) {
	document, err := ParseDraft(encodeDraft(t, validDraft()))
	if err != nil {
		t.Fatal(err)
	}
	values, err := Resolve(document, map[string]json.RawMessage{
		"query": json.RawMessage(`"hello"`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if text, ok := values.String("query"); !ok || text != "hello" {
		t.Fatalf("query = %+v", values["query"])
	}
	if box, ok := values.BBox("target"); !ok || box.W != 0.2 {
		t.Fatalf("target = %+v", values["target"])
	}

	if _, err := Resolve(document, nil); err == nil {
		t.Fatal("missing required parameter must fail")
	}
	if _, err := Resolve(document, map[string]json.RawMessage{"unknown": json.RawMessage(`1`)}); err == nil {
		t.Fatal("unknown parameter must fail")
	}
	if _, err := Resolve(document, map[string]json.RawMessage{
		"query": json.RawMessage(`123`),
	}); err == nil {
		t.Fatal("wrong parameter type must fail")
	}
	if _, err := Resolve(document, map[string]json.RawMessage{
		"query": json.RawMessage(`""`),
	}); err == nil {
		t.Fatal("minLength violation must fail")
	}
}

func TestParamSchemaRangesAndEnum(t *testing.T) {
	draft := validDraft()
	draft["params"] = map[string]any{
		"mode":     map[string]any{"type": "enum", "enum": []any{"fast", "safe"}, "default": "fast"},
		"count":    map[string]any{"type": "integer", "minimum": 1, "maximum": 3, "default": 1},
		"position": map[string]any{"type": "point", "default": map[string]any{"x": 0.5, "y": 0.5}},
	}
	draft["steps"] = []any{
		map[string]any{"kind": "action", "action": map[string]any{
			"type": "click", "target": map[string]any{"kind": "param", "param": "position"},
		}},
		map[string]any{"kind": "action", "action": map[string]any{"type": "type_text", "text_param": "mode"}},
	}
	draft["preconditions"] = []any{}
	draft["postconditions"] = []any{}
	document, err := ParseDraft(encodeDraft(t, draft))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(document, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(document, map[string]json.RawMessage{"count": json.RawMessage(`4`)}); err == nil {
		t.Fatal("maximum violation must fail")
	}
	if _, err := Resolve(document, map[string]json.RawMessage{"count": json.RawMessage(`1.5`)}); err == nil {
		t.Fatal("non-integer must fail")
	}
	if _, err := Resolve(document, map[string]json.RawMessage{"mode": json.RawMessage(`"other"`)}); err == nil {
		t.Fatal("enum violation must fail")
	}
	if _, err := Resolve(document, map[string]json.RawMessage{"position": json.RawMessage(`{"x":1.5,"y":0.5}`)}); err == nil {
		t.Fatal("out-of-range point must fail")
	}

	draft["params"] = map[string]any{"count": map[string]any{"type": "integer", "required": true, "default": 1}}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("required parameter with a default must fail")
	}
}

func TestConditionRules(t *testing.T) {
	draft := validDraft()
	draft["preconditions"] = []any{
		map[string]any{"kind": "pixel_changed", "bbox": map[string]any{"kind": "normalized", "x": 0, "y": 0, "w": 1, "h": 1}},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("pixel precondition has no baseline and must fail")
	}

	draft = validDraft()
	draft["steps"] = []any{
		map[string]any{"kind": "if", "condition": map[string]any{"kind": "pixel_same"}, "steps": []any{
			map[string]any{"kind": "wait", "wait_ms": 1},
		}},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("pixel condition inside if must fail")
	}

	draft = validDraft()
	draft["preconditions"] = []any{
		map[string]any{"kind": "window", "field": "color", "value": "red"},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("unknown window field must fail")
	}
}

func TestStepRulesAndReferenceChecks(t *testing.T) {
	draft := validDraft()
	draft["steps"] = []any{
		map[string]any{"kind": "repeat", "steps": []any{
			map[string]any{"kind": "wait", "wait_ms": 1},
		}},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("repeat without times must fail")
	}

	draft = validDraft()
	draft["steps"] = []any{
		map[string]any{"kind": "wait", "wait_ms": 30001},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("wait beyond the limit must fail")
	}

	draft = validDraft()
	draft["steps"] = []any{
		map[string]any{"kind": "action", "action": map[string]any{
			"type": "type_text", "text_param": "missing",
		}},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("unknown parameter reference must fail")
	}

	draft = validDraft()
	draft["params"] = map[string]any{
		"point": map[string]any{"type": "bbox"},
	}
	draft["steps"] = []any{
		map[string]any{"kind": "action", "action": map[string]any{
			"type": "drag",
			"from": map[string]any{"kind": "param", "param": "point"},
			"to":   map[string]any{"kind": "normalized", "x": 0.9, "y": 0.9},
		}},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("drag parameter must be a point")
	}
}

func TestSchemaVersionIsRejected(t *testing.T) {
	draft := validDraft()
	draft["schemaVersion"] = 2
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("unsupported schema version must fail")
	}
}

func clickStep() map[string]any {
	return map[string]any{"kind": "action", "action": map[string]any{
		"type": "click", "target": map[string]any{"kind": "normalized", "x": 0.5, "y": 0.5},
	}}
}

func TestExpandedActionBudgetCountsRepeatProduct(t *testing.T) {
	draft := validDraft()
	draft["preconditions"] = []any{}
	draft["postconditions"] = []any{}
	draft["steps"] = []any{
		map[string]any{"kind": "repeat", "times": 20, "steps": []any{
			map[string]any{"kind": "repeat", "times": 20, "steps": []any{clickStep()}},
		}},
	}
	_, err := ParseDraft(encodeDraft(t, draft))
	if err == nil || !strings.Contains(err.Error(), "at most 128 actions") {
		t.Fatalf("repeat product = %v", err)
	}

	draft = validDraft()
	draft["preconditions"] = []any{}
	draft["postconditions"] = []any{}
	draft["params"] = map[string]any{
		"count": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "default": 1},
	}
	draft["steps"] = []any{
		map[string]any{"kind": "repeat", "times_param": "count", "steps": []any{
			map[string]any{"kind": "repeat", "times_param": "count", "steps": []any{clickStep()}},
		}},
	}
	_, err = ParseDraft(encodeDraft(t, draft))
	if err == nil || !strings.Contains(err.Error(), "at most 128 actions") {
		t.Fatalf("times_param repeat product = %v", err)
	}
}

func TestDeepStepNestingIsRejected(t *testing.T) {
	draft := validDraft()
	draft["preconditions"] = []any{}
	draft["postconditions"] = []any{}
	var step any = clickStep()
	for depth := 0; depth < 9; depth++ {
		step = map[string]any{"kind": "repeat", "times": 1, "steps": []any{step}}
	}
	draft["steps"] = []any{step}
	_, err := ParseDraft(encodeDraft(t, draft))
	if err == nil || !strings.Contains(err.Error(), "nesting must be at most 8 levels") {
		t.Fatalf("deep nesting = %v", err)
	}
}

func TestIntegerParametersRejectLossyNumbers(t *testing.T) {
	draft := validDraft()
	draft["preconditions"] = []any{}
	draft["postconditions"] = []any{}
	draft["params"] = map[string]any{"n": map[string]any{"type": "integer"}}
	draft["steps"] = []any{map[string]any{"kind": "wait", "wait_ms": 1}}
	document, err := ParseDraft(encodeDraft(t, draft))
	if err != nil {
		t.Fatal(err)
	}
	rejected := []string{"1e19", "-9223372036854775809", "9007199254740993", "1.5"}
	for _, raw := range rejected {
		if _, err := Resolve(document, map[string]json.RawMessage{"n": json.RawMessage(raw)}); err == nil {
			t.Fatalf("integer %s must be rejected", raw)
		}
	}
	accepted := []string{"0", "1", "-1", "9007199254740992", "-9007199254740992"}
	for _, raw := range accepted {
		if _, err := Resolve(document, map[string]json.RawMessage{"n": json.RawMessage(raw)}); err != nil {
			t.Fatalf("integer %s must be accepted: %v", raw, err)
		}
	}
}

func TestEnumValuesAreBounded(t *testing.T) {
	draft := validDraft()
	draft["preconditions"] = []any{}
	draft["postconditions"] = []any{}
	draft["params"] = map[string]any{
		"mode": map[string]any{"type": "enum", "enum": []any{strings.Repeat("a", MaxEnumValueLength+1)}},
	}
	draft["steps"] = []any{map[string]any{"kind": "wait", "wait_ms": 1}}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("over-long enum value must fail")
	}

	values := make([]any, MaxEnumValues+1)
	for index := range values {
		values[index] = fmt.Sprintf("v%d", index)
	}
	draft["params"] = map[string]any{"mode": map[string]any{"type": "enum", "enum": values}}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil {
		t.Fatal("too many enum values must fail")
	}
}

func TestPixelConditionsRequireExplicitRectangles(t *testing.T) {
	draft := validDraft()
	draft["preconditions"] = []any{}
	draft["steps"] = []any{map[string]any{"kind": "wait", "wait_ms": 1}}
	draft["postconditions"] = []any{
		map[string]any{"kind": "pixel_changed", "bbox": map[string]any{"kind": "normalized", "x": 0.1, "y": 0.1}},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil || !strings.Contains(err.Error(), "explicit rectangle") {
		t.Fatalf("point pixel bbox = %v", err)
	}

	draft = validDraft()
	draft["preconditions"] = []any{}
	draft["params"] = map[string]any{
		"spot": map[string]any{"type": "point", "default": map[string]any{"x": 0.5, "y": 0.5}},
	}
	draft["steps"] = []any{map[string]any{"kind": "wait", "wait_ms": 1}}
	draft["postconditions"] = []any{
		map[string]any{"kind": "pixel_changed", "bbox": map[string]any{"kind": "param", "param": "spot"}},
	}
	if _, err := ParseDraft(encodeDraft(t, draft)); err == nil || !strings.Contains(err.Error(), "bbox parameter") {
		t.Fatalf("point parameter pixel bbox = %v", err)
	}
}
