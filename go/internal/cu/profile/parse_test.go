package profile

import (
	"encoding/json"
	"errors"
	"testing"
)

const validDefault = `"default":{"observe":["pixel"],"act":["desk_input","desk_macro"],"version":1,"updatedAt":1,"updatedBy":"system"}`

func documentJSON(apps string) string {
	if apps == "" {
		apps = "[]"
	}
	return `{"schemaVersion":1,"revision":0,` + validDefault + `,"apps":` + apps + `}`
}

func appJSON(overrides string) string {
	base := map[string]any{}
	_ = json.Unmarshal([]byte(`{
		"id":"wechat",
		"match":{"exe":"WeChat.exe"},
		"observe":["pixel"],
		"act":["desk_input","desk_macro"],
		"version":1,
		"updatedAt":1,
		"updatedBy":"user"
	}`), &base)
	if overrides != "" {
		var patch map[string]any
		if err := json.Unmarshal([]byte(overrides), &patch); err != nil {
			panic(err)
		}
		for key, value := range patch {
			if value == nil {
				delete(base, key)
			} else {
				base[key] = value
			}
		}
	}
	encoded, _ := json.Marshal(base)
	return string(encoded)
}

func TestDefaultDocumentIsValidAndNormalizesMatchArrays(t *testing.T) {
	document, err := ParseDocument([]byte(documentJSON("[" + appJSON("") + "]")))
	if err != nil {
		t.Fatal(err)
	}
	if document.Revision != 0 || len(document.Apps) != 1 {
		t.Fatalf("unexpected document: %+v", document)
	}
	if len(document.Apps[0].Match.Exe) != 1 || document.Apps[0].Match.Exe[0] != "WeChat.exe" {
		t.Fatalf("match not normalized: %+v", document.Apps[0].Match)
	}
	if document.Apps[0].Version != 1 || document.Apps[0].UpdatedBy != "user" {
		t.Fatalf("metadata not preserved: %+v", document.Apps[0])
	}
}

func TestParseRejectsMissingAndEmptyMatch(t *testing.T) {
	for name, raw := range map[string]string{
		"missing": documentJSON("[" + appJSON(`{"match":null}`) + "]"),
		"empty":   documentJSON("[" + appJSON(`{"match":{}}`) + "]"),
		"unknown": documentJSON("[" + appJSON(`{"match":{"executable":"x"}}`) + "]"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseDocument([]byte(raw)); err == nil {
				t.Fatal("expected validation failure")
			} else {
				var validation *ValidationError
				if !errors.As(err, &validation) || len(validation.Issues) == 0 {
					t.Fatalf("expected ValidationError, got %T", err)
				}
			}
		})
	}
}

func TestParseRejectsUnknownAndEmptyChains(t *testing.T) {
	for name, raw := range map[string]string{
		"unknown observe": documentJSON("[" + appJSON(`{"observe":["pixel","ocr"]}`) + "]"),
		"empty observe":   documentJSON("[" + appJSON(`{"observe":[]}`) + "]"),
		"empty act":       documentJSON("[" + appJSON(`{"act":[]}`) + "]"),
		"unknown act":     documentJSON("[" + appJSON(`{"act":["robot"]}`) + "]"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseDocument([]byte(raw)); err == nil {
				t.Fatal("expected validation failure")
			}
		})
	}
}

func TestParseRejectsInvalidAndDuplicateIDs(t *testing.T) {
	cases := []string{
		documentJSON("[" + appJSON(`{"id":"WeChat"}`) + "]"),
		documentJSON("[" + appJSON(`{"id":"wechat "}`) + "]"),
		documentJSON("[" + appJSON(`{"id":"default"}`) + "]"),
		documentJSON("[" + appJSON("") + "," + appJSON("") + "]"),
	}
	for index, raw := range cases {
		if _, err := ParseDocument([]byte(raw)); err == nil {
			t.Fatalf("case %d: expected validation failure", index)
		}
	}
}

func TestUIAPatternRequiresUIAObservation(t *testing.T) {
	invalid := documentJSON("[" + appJSON(`{"observe":["pixel"],"act":["uia_pattern","desk_input"]}`) + "]")
	if _, err := ParseDocument([]byte(invalid)); err == nil {
		t.Fatal("uia_pattern without uia observation must be rejected")
	}
	valid := documentJSON("[" + appJSON(`{"observe":["uia"],"act":["uia_pattern","desk_input"]}`) + "]")
	document, err := ParseDocument([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if document.Apps[0].Observe[0] != "uia" {
		t.Fatalf("unexpected profile: %+v", document.Apps[0])
	}
}

func TestCDPActionsRequireCDPObservation(t *testing.T) {
	invalid := documentJSON("[" + appJSON(`{"observe":["pixel"],"act":["cdp","desk_input"]}`) + "]")
	if _, err := ParseDocument([]byte(invalid)); err == nil {
		t.Fatal("cdp act without cdp observation must be rejected")
	}
	invalidFallback := documentJSON("[" + appJSON(`{"observe":["pixel"],"act":["desk_input"],"fallback":{"on":["cdp_unavailable"],"act":["cdp"]}}`) + "]")
	if _, err := ParseDocument([]byte(invalidFallback)); err == nil {
		t.Fatal("fallback cdp without cdp observation must be rejected")
	}
	valid := documentJSON("[" + appJSON(`{"observe":["cdp"],"act":["cdp","desk_input"],"fallback":{"on":["cdp_unavailable"],"act":["desk_input"]}}`) + "]")
	if _, err := ParseDocument([]byte(valid)); err != nil {
		t.Fatal(err)
	}
}

func TestFallbackCannotEnableUIAWithoutObservation(t *testing.T) {
	invalid := documentJSON("[" + appJSON(`{"fallback":{"on":["element_missing"],"act":["uia_pattern"]}}`) + "]")
	if _, err := ParseDocument([]byte(invalid)); err == nil {
		t.Fatal("fallback uia_pattern without uia observation must be rejected")
	}
	valid := documentJSON("[" + appJSON(`{"observe":["uia"],"act":["uia_pattern"],"fallback":{"on":["element_missing"],"act":["desk_input"]}}`) + "]")
	if _, err := ParseDocument([]byte(valid)); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultRejectsUIAAndCDP(t *testing.T) {
	documents := []string{
		`{"schemaVersion":1,"revision":0,"default":{"observe":["pixel","uia"],"act":["desk_input","desk_macro"],"version":1,"updatedAt":1,"updatedBy":"system"},"apps":[]}`,
		`{"schemaVersion":1,"revision":0,"default":{"observe":["cdp"],"act":["desk_input","desk_macro"],"version":1,"updatedAt":1,"updatedBy":"system"},"apps":[]}`,
		`{"schemaVersion":1,"revision":0,"default":{"observe":["pixel"],"act":["uia_pattern"],"version":1,"updatedAt":1,"updatedBy":"system"},"apps":[]}`,
		`{"schemaVersion":1,"revision":0,"default":{"observe":["pixel"],"act":["desk_input","desk_macro"],"fallback":{"observe":["uia"]},"version":1,"updatedAt":1,"updatedBy":"system"},"apps":[]}`,
	}
	for index, raw := range documents {
		if _, err := ParseDocument([]byte(raw)); err == nil {
			t.Fatalf("document %d: default UIA/CDP must be rejected", index)
		}
	}
}

func TestParseRejectsUnknownFieldsAndBadMetadata(t *testing.T) {
	cases := []string{
		documentJSON("[" + appJSON(`{"constraints":{"allowUia":true}}`) + "]"),
		documentJSON("[" + appJSON(`{"fallback":{"on":["made_up"]}}`) + "]"),
		documentJSON("[" + appJSON(`{"version":0}`) + "]"),
		documentJSON("[" + appJSON(`{"updatedBy":" "}`) + "]"),
		`{"schemaVersion":1,"revision":0,` + validDefault + `,"apps":[],"extra":1}`,
	}
	for index, raw := range cases {
		if _, err := ParseDocument([]byte(raw)); err == nil {
			t.Fatalf("case %d: expected validation failure", index)
		}
	}
}

func TestBuiltInExamplesAreValidDrafts(t *testing.T) {
	for _, example := range Examples() {
		if _, err := ParseAppDraft(example.Profile); err != nil {
			t.Fatalf("example %s: %v", example.ID, err)
		}
	}
}

func TestValidateAppDraftNormalizesAndRejects(t *testing.T) {
	draft, err := ParseAppDraft([]byte(`{"id":"browser","match":{"exe":"msedge.exe","domain":"example.com"},"observe":["cdp"],"act":["desk_input"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(draft.Match.Exe) != 1 || draft.Match.Exe[0] != "msedge.exe" {
		t.Fatalf("draft not normalized: %+v", draft.Match)
	}
	if _, err := ParseAppDraft([]byte(`{"id":"browser","match":{"exe":"msedge.exe"},"observe":["cdp"],"act":["desk_input"],"unknown":1}`)); err == nil {
		t.Fatal("unknown field must be rejected")
	}
}
