package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var profileIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// RouteReservedIDs are literal segments owned by the HTTP router. They are not
// valid profile ids even though the shared schema only reserves "default".
var RouteReservedIDs = map[string]bool{"history": true, "examples": true, "rollback": true}

// ValidAppID reports whether id is a legal application profile id.
func ValidAppID(id string) bool {
	return id != "default" && profileIDPattern.MatchString(id)
}

var (
	appDraftKeys      = []string{"id", "match", "observe", "act", "constraints", "fallback"}
	appStoredKeys     = append(append([]string{}, appDraftKeys...), "version", "updatedAt", "updatedBy")
	defaultDraftKeys  = []string{"observe", "act", "constraints", "fallback"}
	defaultStoredKeys = append(append([]string{}, defaultDraftKeys...), "version", "updatedAt", "updatedBy")
	documentKeys      = []string{"schemaVersion", "revision", "default", "apps"}
	matchKeys         = []string{"exe", "process", "windowClass", "windowTitle", "url", "domain"}
	constraintKeys    = []string{"foregroundOnly", "maskWindow", "pauseOnUserInput"}
	fallbackKeys      = []string{"on", "observe", "act"}
	snapshotKeys      = []string{"schemaVersion", "document", "history", "lastVersions"}
	revisionKeys      = []string{"revision", "document", "savedAt", "savedBy", "note"}
)

type issueList struct{ items []Issue }

func (l *issueList) add(path, message string) {
	l.items = append(l.items, Issue{Path: path, Message: message})
}

func trimJSON(raw json.RawMessage) []byte { return bytes.TrimSpace(raw) }

func isJSONNull(raw json.RawMessage) bool { return bytes.Equal(trimJSON(raw), []byte("null")) }

func decodeObject(raw json.RawMessage, path string, issues *issueList) (map[string]json.RawMessage, bool) {
	trimmed := trimJSON(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		issues.add(path, "must be an object")
		return nil, false
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		issues.add(path, "must be an object: "+err.Error())
		return nil, false
	}
	if object == nil {
		object = map[string]json.RawMessage{}
	}
	return object, true
}

func checkKnownKeys(object map[string]json.RawMessage, path string, allowed []string, issues *issueList) {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	known := map[string]bool{}
	for _, key := range allowed {
		known[key] = true
	}
	for _, key := range keys {
		if !known[key] {
			issues.add(joinPath(path, key), fmt.Sprintf("unknown field %q; allowed: %s", key, strings.Join(allowed, ", ")))
		}
	}
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func decodeString(raw json.RawMessage, path string, issues *issueList) (string, bool) {
	trimmed := trimJSON(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		issues.add(path, "must be a string")
		return "", false
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		issues.add(path, "must be a string")
		return "", false
	}
	return value, true
}

func decodeInt(raw json.RawMessage, path string, issues *issueList, minimum int) (int, bool) {
	trimmed := trimJSON(raw)
	value, err := strconv.Atoi(string(trimmed))
	if err != nil || value < minimum {
		issues.add(path, fmt.Sprintf("must be an integer >= %d", minimum))
		return 0, false
	}
	return value, true
}

func decodeNumber(raw json.RawMessage, path string, issues *issueList, minimum float64) (float64, bool) {
	trimmed := trimJSON(raw)
	value, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil || value < minimum {
		issues.add(path, fmt.Sprintf("must be a number >= %v", minimum))
		return 0, false
	}
	return value, true
}

func decodeBool(raw json.RawMessage, path string, issues *issueList) (bool, bool) {
	trimmed := string(trimJSON(raw))
	switch trimmed {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		issues.add(path, "must be a boolean")
		return false, false
	}
}

// parseStringList accepts a single string or a non-empty array of unique,
// trimmed, non-empty strings. It returns false when the value is present but
// invalid; callers distinguish absence before calling it.
func parseStringList(raw json.RawMessage, path string, issues *issueList) ([]string, bool) {
	trimmed := trimJSON(raw)
	if len(trimmed) == 0 || isJSONNull(trimmed) {
		issues.add(path, "must be a string or a non-empty array of strings")
		return nil, false
	}

	var values []string
	if trimmed[0] == '"' {
		value, ok := decodeString(trimmed, path, issues)
		if !ok {
			return nil, false
		}
		values = []string{value}
	} else if trimmed[0] == '[' {
		var elements []json.RawMessage
		if err := json.Unmarshal(trimmed, &elements); err != nil {
			issues.add(path, "must be a string or a non-empty array of strings")
			return nil, false
		}
		if len(elements) == 0 {
			issues.add(path, "must not be empty")
			return nil, false
		}
		values = make([]string, 0, len(elements))
		for index, element := range elements {
			value, ok := decodeString(element, fmt.Sprintf("%s[%d]", path, index), issues)
			if !ok {
				continue
			}
			values = append(values, value)
		}
	} else {
		issues.add(path, "must be a string or a non-empty array of strings")
		return nil, false
	}

	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for index, value := range values {
		itemPath := fmt.Sprintf("%s[%d]", path, index)
		if strings.TrimSpace(value) == "" {
			issues.add(itemPath, "must be a non-empty string")
			continue
		}
		if value != strings.TrimSpace(value) {
			issues.add(itemPath, "must not have leading or trailing whitespace")
			continue
		}
		if seen[value] {
			issues.add(itemPath, fmt.Sprintf("duplicate value %q", value))
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func parseChain(raw json.RawMessage, path string, allowed []string, issues *issueList, label string) ([]string, bool) {
	list, ok := parseStringList(raw, path, issues)
	if !ok {
		return nil, false
	}
	known := map[string]bool{}
	for _, value := range allowed {
		known[value] = true
	}
	out := make([]string, 0, len(list))
	for index, value := range list {
		if !known[value] {
			issues.add(fmt.Sprintf("%s[%d]", path, index), fmt.Sprintf("unknown %s %q; allowed: %s", label, value, strings.Join(allowed, ", ")))
			continue
		}
		out = append(out, value)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func sameSequence(values, expected []string) bool {
	if len(values) != len(expected) {
		return false
	}
	for index := range values {
		if values[index] != expected[index] {
			return false
		}
	}
	return true
}

func parseMatch(raw json.RawMessage, path string, issues *issueList) (Match, bool) {
	object, ok := decodeObject(raw, path, issues)
	if !ok {
		return Match{}, false
	}
	checkKnownKeys(object, path, matchKeys, issues)

	var match Match
	populated := 0
	assign := func(key string, target *[]string) {
		value, exists := object[key]
		if !exists {
			return
		}
		list, valid := parseStringList(value, joinPath(path, key), issues)
		if valid {
			*target = list
			populated++
		}
	}
	assign("exe", &match.Exe)
	assign("process", &match.Process)
	assign("windowClass", &match.WindowClass)
	assign("windowTitle", &match.WindowTitle)
	assign("url", &match.URL)
	assign("domain", &match.Domain)

	if populated == 0 {
		issues.add(path, "match must contain at least one of exe/process, windowClass/windowTitle, url/domain")
		return match, false
	}
	return match, true
}

func parseConstraints(raw json.RawMessage, path string, issues *issueList) (*Constraints, bool) {
	if isJSONNull(raw) {
		issues.add(path, "constraints must be an object")
		return nil, false
	}
	object, ok := decodeObject(raw, path, issues)
	if !ok {
		return nil, false
	}
	checkKnownKeys(object, path, constraintKeys, issues)

	constraints := &Constraints{}
	valid := true
	assign := func(key string, target **bool) {
		value, exists := object[key]
		if !exists {
			return
		}
		flag, ok := decodeBool(value, joinPath(path, key), issues)
		if !ok {
			valid = false
			return
		}
		*target = &flag
	}
	assign("foregroundOnly", &constraints.ForegroundOnly)
	assign("maskWindow", &constraints.MaskWindow)
	assign("pauseOnUserInput", &constraints.PauseOnUserInput)
	return constraints, valid
}

func parseFallback(raw json.RawMessage, path string, issues *issueList, uiaEnabled, cdpEnabled, isDefault bool) (*Fallback, bool) {
	if isJSONNull(raw) {
		issues.add(path, "fallback must be an object")
		return nil, false
	}
	object, ok := decodeObject(raw, path, issues)
	if !ok {
		return nil, false
	}
	checkKnownKeys(object, path, fallbackKeys, issues)

	fallback := &Fallback{}
	valid := true
	hasChain := false

	if value, exists := object["on"]; exists {
		if list, ok := parseChain(value, joinPath(path, "on"), ActionErrors, issues, "error category"); ok {
			fallback.On = list
		} else {
			valid = false
		}
	}

	if value, exists := object["observe"]; exists {
		list, ok := parseChain(value, joinPath(path, "observe"), ObserveProviders, issues, "observe provider")
		if !ok {
			valid = false
		} else {
			if isDefault {
				for _, provider := range list {
					if !contains(defaultObserveChain, provider) {
						issues.add(joinPath(path, "observe"), "the default fallback chain may only use pixel observation")
						valid = false
					}
				}
			} else if !uiaEnabled && contains(list, ObserveUIA) {
				issues.add(joinPath(path, "observe"), "fallback references uia but the profile observe chain does not enable uia")
				valid = false
			} else if !cdpEnabled && contains(list, ObserveCDP) {
				issues.add(joinPath(path, "observe"), "fallback references cdp but the profile observe chain does not enable cdp")
				valid = false
			}
			fallback.Observe = list
			hasChain = true
		}
	}

	if value, exists := object["act"]; exists {
		list, ok := parseChain(value, joinPath(path, "act"), ActionBackends, issues, "action backend")
		if !ok {
			valid = false
		} else {
			if isDefault {
				for _, backend := range list {
					if !contains(defaultActChain, backend) {
						issues.add(joinPath(path, "act"), "the default fallback chain may only use desk_input/desk_macro")
						valid = false
					}
				}
			} else if !uiaEnabled && contains(list, ActUIAPattern) {
				issues.add(joinPath(path, "act"), "fallback references uia_pattern but the profile observe chain does not enable uia")
				valid = false
			} else if !cdpEnabled && contains(list, ActCDP) {
				issues.add(joinPath(path, "act"), "fallback references cdp but the profile observe chain does not enable cdp")
				valid = false
			}
			fallback.Act = list
			hasChain = true
		}
	}

	if !hasChain {
		issues.add(path, "fallback must provide observe or act")
		valid = false
	}
	return fallback, valid
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func parseMetadata(object map[string]json.RawMessage, path string, issues *issueList) (int, float64, string, bool) {
	valid := true

	version, ok := decodeInt(object["version"], joinPath(path, "version"), issues, 1)
	if !ok {
		valid = false
	}
	updatedAt, ok := decodeNumber(object["updatedAt"], joinPath(path, "updatedAt"), issues, 0)
	if !ok {
		valid = false
	}
	updatedBy, ok := decodeString(object["updatedBy"], joinPath(path, "updatedBy"), issues)
	if !ok || strings.TrimSpace(updatedBy) == "" {
		if ok {
			issues.add(joinPath(path, "updatedBy"), "must be a non-empty string")
		}
		valid = false
	}
	if !valid {
		return 0, 0, "", false
	}
	return version, updatedAt, strings.TrimSpace(updatedBy), true
}

func parseAppProfile(raw json.RawMessage, path string, issues *issueList, stored bool) (AppProfileDraft, AppProfile, bool) {
	object, ok := decodeObject(raw, path, issues)
	if !ok {
		return AppProfileDraft{}, AppProfile{}, false
	}
	allowed := appDraftKeys
	if stored {
		allowed = appStoredKeys
	}
	checkKnownKeys(object, path, allowed, issues)

	valid := true
	id, ok := decodeString(object["id"], joinPath(path, "id"), issues)
	if !ok || strings.TrimSpace(id) == "" {
		if ok {
			issues.add(joinPath(path, "id"), "must be a non-empty string")
		}
		valid = false
	} else if id != strings.TrimSpace(id) {
		issues.add(joinPath(path, "id"), "must not have leading or trailing whitespace")
		valid = false
	} else if id == "default" {
		issues.add(joinPath(path, "id"), `"default" is reserved for the default profile`)
		valid = false
	} else if !profileIDPattern.MatchString(id) {
		issues.add(joinPath(path, "id"), "must use lowercase letters, digits, dots, underscores and hyphens, start with a letter or digit, and be at most 64 characters")
		valid = false
	}

	match, matchOK := parseMatch(object["match"], joinPath(path, "match"), issues)
	if !matchOK {
		valid = false
	}

	observe, observeOK := parseChain(object["observe"], joinPath(path, "observe"), ObserveProviders, issues, "observe provider")
	if !observeOK {
		valid = false
	}
	act, actOK := parseChain(object["act"], joinPath(path, "act"), ActionBackends, issues, "action backend")
	if !actOK {
		valid = false
	}

	var constraints *Constraints
	if value, exists := object["constraints"]; exists {
		parsed, ok := parseConstraints(value, joinPath(path, "constraints"), issues)
		if !ok {
			valid = false
		}
		constraints = parsed
	}

	uiaEnabled := contains(observe, ObserveUIA)
	cdpEnabled := contains(observe, ObserveCDP)
	var fallback *Fallback
	if value, exists := object["fallback"]; exists {
		parsed, ok := parseFallback(value, joinPath(path, "fallback"), issues, uiaEnabled, cdpEnabled, false)
		if !ok {
			valid = false
		}
		fallback = parsed
	}

	if contains(act, ActUIAPattern) && !uiaEnabled {
		issues.add(joinPath(path, "act"), "the act chain contains uia_pattern but the observe chain does not enable uia")
		valid = false
	}
	if contains(act, ActCDP) && !cdpEnabled {
		issues.add(joinPath(path, "act"), "the act chain contains cdp but the observe chain does not enable cdp")
		valid = false
	}

	draft := AppProfileDraft{
		ID:          id,
		Match:       match,
		Observe:     observe,
		Act:         act,
		Constraints: constraints,
		Fallback:    fallback,
	}
	storedProfile := AppProfile{
		ID:          draft.ID,
		Match:       draft.Match,
		Observe:     draft.Observe,
		Act:         draft.Act,
		Constraints: draft.Constraints,
		Fallback:    draft.Fallback,
	}
	if stored {
		version, updatedAt, updatedBy, ok := parseMetadata(object, path, issues)
		if !ok {
			valid = false
		}
		storedProfile.Version = version
		storedProfile.UpdatedAt = updatedAt
		storedProfile.UpdatedBy = updatedBy
	}
	return draft, storedProfile, valid
}

func parseDefaultProfile(raw json.RawMessage, path string, issues *issueList, stored bool) (DefaultProfileDraft, DefaultProfile, bool) {
	object, ok := decodeObject(raw, path, issues)
	if !ok {
		return DefaultProfileDraft{}, DefaultProfile{}, false
	}
	allowed := defaultDraftKeys
	if stored {
		allowed = defaultStoredKeys
	}
	checkKnownKeys(object, path, allowed, issues)

	valid := true
	observe, observeOK := parseChain(object["observe"], joinPath(path, "observe"), ObserveProviders, issues, "observe provider")
	if !observeOK {
		valid = false
	} else if !sameSequence(observe, defaultObserveChain) {
		issues.add(joinPath(path, "observe"), "default only allows pixel observation; UIA/CDP must be enabled by an app profile")
		valid = false
	}
	act, actOK := parseChain(object["act"], joinPath(path, "act"), ActionBackends, issues, "action backend")
	if !actOK {
		valid = false
	} else if !sameSequence(act, defaultActChain) {
		issues.add(joinPath(path, "act"), "default only allows desk_input/desk_macro; UIA/CDP must be enabled by an app profile")
		valid = false
	}

	var constraints *Constraints
	if value, exists := object["constraints"]; exists {
		parsed, ok := parseConstraints(value, joinPath(path, "constraints"), issues)
		if !ok {
			valid = false
		}
		constraints = parsed
	}

	var fallback *Fallback
	if value, exists := object["fallback"]; exists {
		parsed, ok := parseFallback(value, joinPath(path, "fallback"), issues, false, false, true)
		if !ok {
			valid = false
		}
		fallback = parsed
	}

	draft := DefaultProfileDraft{
		Observe:     observe,
		Act:         act,
		Constraints: constraints,
		Fallback:    fallback,
	}
	storedProfile := DefaultProfile{
		Observe:     draft.Observe,
		Act:         draft.Act,
		Constraints: draft.Constraints,
		Fallback:    draft.Fallback,
	}
	if stored {
		version, updatedAt, updatedBy, ok := parseMetadata(object, path, issues)
		if !ok {
			valid = false
		}
		storedProfile.Version = version
		storedProfile.UpdatedAt = updatedAt
		storedProfile.UpdatedBy = updatedBy
	}
	return draft, storedProfile, valid
}

func parseDocument(raw json.RawMessage, path string, issues *issueList) (Document, bool) {
	document := Document{Apps: []AppProfile{}}
	object, ok := decodeObject(raw, path, issues)
	if !ok {
		return document, false
	}
	checkKnownKeys(object, path, documentKeys, issues)

	valid := true
	schemaVersion, ok := decodeInt(object["schemaVersion"], joinPath(path, "schemaVersion"), issues, 0)
	if !ok || schemaVersion != SchemaVersion {
		if ok {
			issues.add(joinPath(path, "schemaVersion"), fmt.Sprintf("must be %d", SchemaVersion))
		}
		valid = false
	}
	document.SchemaVersion = SchemaVersion

	revision, ok := decodeInt(object["revision"], joinPath(path, "revision"), issues, 0)
	if !ok {
		valid = false
	}
	document.Revision = revision

	if _, defaultValue, ok := parseDefaultProfile(object["default"], joinPath(path, "default"), issues, true); ok {
		document.Default = defaultValue
	} else {
		valid = false
	}

	appsRaw, exists := object["apps"]
	if !exists || isJSONNull(appsRaw) {
		issues.add(joinPath(path, "apps"), "must be an array")
		valid = false
	} else {
		trimmed := trimJSON(appsRaw)
		if len(trimmed) == 0 || trimmed[0] != '[' {
			issues.add(joinPath(path, "apps"), "must be an array")
			valid = false
		} else {
			var elements []json.RawMessage
			if err := json.Unmarshal(trimmed, &elements); err != nil {
				issues.add(joinPath(path, "apps"), "must be an array")
				valid = false
			} else {
				ids := map[string]bool{}
				for index, element := range elements {
					appPath := fmt.Sprintf("%s.apps[%d]", path, index)
					_, app, ok := parseAppProfile(element, appPath, issues, true)
					if !ok {
						valid = false
						continue
					}
					if ids[app.ID] {
						issues.add(joinPath(appPath, "id"), fmt.Sprintf("duplicate profile id %q", app.ID))
						valid = false
						continue
					}
					ids[app.ID] = true
					document.Apps = append(document.Apps, app)
				}
			}
		}
	}
	return document, valid
}

// ParseDocument validates and normalizes a profile document.
func ParseDocument(raw []byte) (Document, error) {
	var issues issueList
	document, ok := parseDocument(raw, "document", &issues)
	if !ok || len(issues.items) > 0 {
		return Document{}, &ValidationError{Issues: issues.items}
	}
	return document, nil
}

// ValidateDocument validates a document that was assembled in memory.
func ValidateDocument(document Document) error {
	raw, err := json.Marshal(document)
	if err != nil {
		return err
	}
	_, err = ParseDocument(raw)
	return err
}

// ParseAppDraft validates and normalizes an application profile draft.
func ParseAppDraft(raw []byte) (AppProfileDraft, error) {
	var issues issueList
	draft, _, ok := parseAppProfile(raw, "profile", &issues, false)
	if !ok || len(issues.items) > 0 {
		return AppProfileDraft{}, &ValidationError{Issues: issues.items}
	}
	return draft, nil
}

// ValidateAppDraft validates a draft assembled in memory.
func ValidateAppDraft(draft AppProfileDraft) error {
	raw, err := json.Marshal(draft)
	if err != nil {
		return err
	}
	_, err = ParseAppDraft(raw)
	return err
}

// ParseDefaultDraft validates and normalizes the default draft.
func ParseDefaultDraft(raw []byte) (DefaultProfileDraft, error) {
	var issues issueList
	draft, _, ok := parseDefaultProfile(raw, "default", &issues, false)
	if !ok || len(issues.items) > 0 {
		return DefaultProfileDraft{}, &ValidationError{Issues: issues.items}
	}
	return draft, nil
}

// ValidateDefaultDraft validates a default draft assembled in memory.
func ValidateDefaultDraft(draft DefaultProfileDraft) error {
	raw, err := json.Marshal(draft)
	if err != nil {
		return err
	}
	_, err = ParseDefaultDraft(raw)
	return err
}

// ParseSnapshot validates the persisted store, including every historical
// document, so a hand-edited snapshot cannot bypass the UIA constraints.
func ParseSnapshot(raw []byte) (Snapshot, error) {
	var issues issueList
	snapshot := Snapshot{History: []Revision{}, LastVersions: map[string]int{}}

	object, ok := decodeObject(raw, "snapshot", &issues)
	if !ok {
		return Snapshot{}, &ValidationError{Issues: issues.items}
	}
	checkKnownKeys(object, "snapshot", snapshotKeys, &issues)
	snapshot.SchemaVersion = SchemaVersion

	if schemaVersion, ok := decodeInt(object["schemaVersion"], "schemaVersion", &issues, 0); !ok || schemaVersion != SchemaVersion {
		if ok {
			issues.add("schemaVersion", fmt.Sprintf("must be %d", SchemaVersion))
		}
	}

	lastVersionsValid := false
	if rawVersions, exists := object["lastVersions"]; !exists || isJSONNull(rawVersions) {
		issues.add("lastVersions", "must be an object")
	} else {
		versions, ok := decodeObject(rawVersions, "lastVersions", &issues)
		if ok {
			lastVersionsValid = true
			for id, rawVersion := range versions {
				if id != "default" && !ValidAppID(id) {
					issues.add("lastVersions."+id, `key must be a valid profile id or "default"`)
				}
				version, ok := decodeInt(rawVersion, "lastVersions."+id, &issues, 1)
				if ok {
					snapshot.LastVersions[id] = version
				}
			}
		}
	}

	document, documentOK := parseDocument(object["document"], "document", &issues)
	snapshot.Document = document

	lastRevision := -1
	if rawHistory, exists := object["history"]; exists {
		if isJSONNull(rawHistory) {
			issues.add("history", "must be an array")
		} else {
			trimmed := trimJSON(rawHistory)
			if len(trimmed) == 0 || trimmed[0] != '[' {
				issues.add("history", "must be an array")
			} else {
				var elements []json.RawMessage
				if err := json.Unmarshal(trimmed, &elements); err != nil {
					issues.add("history", "must be an array")
				} else {
					for index, element := range elements {
						path := fmt.Sprintf("history[%d]", index)
						entry, ok := parseRevision(element, path, &issues)
						if !ok {
							continue
						}
						if entry.Revision > document.Revision && documentOK {
							issues.add(path+".revision", "must not be higher than the current document revision")
							continue
						}
						if entry.Revision <= lastRevision {
							issues.add(path+".revision", "history must be strictly ascending by revision")
							continue
						}
						lastRevision = entry.Revision
						snapshot.History = append(snapshot.History, entry)
					}
				}
			}
		}
	}

	if lastVersionsValid && documentOK {
		checkMark := func(id string, version int, path string) {
			mark, exists := snapshot.LastVersions[id]
			if !exists {
				issues.add(path, fmt.Sprintf("lastVersions is missing the high-water mark for %q", id))
			} else if mark < version {
				issues.add(path, fmt.Sprintf("lastVersions[%q]=%d is lower than an allocated version %d", id, mark, version))
			}
		}
		checkMark("default", document.Default.Version, "lastVersions.default")
		for _, app := range document.Apps {
			checkMark(app.ID, app.Version, "lastVersions."+app.ID)
		}
		for _, entry := range snapshot.History {
			checkMark("default", entry.Document.Default.Version, "lastVersions.default")
			for _, app := range entry.Document.Apps {
				checkMark(app.ID, app.Version, "lastVersions."+app.ID)
			}
		}
	}

	if len(issues.items) > 0 || !documentOK {
		return Snapshot{}, &ValidationError{Issues: issues.items}
	}
	return snapshot, nil
}

func parseRevision(raw json.RawMessage, path string, issues *issueList) (Revision, bool) {
	object, ok := decodeObject(raw, path, issues)
	if !ok {
		return Revision{}, false
	}
	checkKnownKeys(object, path, revisionKeys, issues)

	valid := true
	revision, ok := decodeInt(object["revision"], joinPath(path, "revision"), issues, 0)
	if !ok {
		valid = false
	}
	savedAt, ok := decodeNumber(object["savedAt"], joinPath(path, "savedAt"), issues, 0)
	if !ok {
		valid = false
	}
	savedBy, ok := decodeString(object["savedBy"], joinPath(path, "savedBy"), issues)
	if !ok || strings.TrimSpace(savedBy) == "" {
		if ok {
			issues.add(joinPath(path, "savedBy"), "must be a non-empty string")
		}
		valid = false
	}
	note := ""
	if value, exists := object["note"]; exists {
		parsed, ok := decodeString(value, joinPath(path, "note"), issues)
		if !ok {
			valid = false
		}
		note = parsed
	}

	document, documentOK := parseDocument(object["document"], joinPath(path, "document"), issues)
	if !documentOK {
		valid = false
	} else if revision != document.Revision {
		issues.add(joinPath(path, "revision"), "must equal document.revision")
		valid = false
	}

	if !valid {
		return Revision{}, false
	}
	return Revision{
		Revision: revision,
		Document: document,
		SavedAt:  savedAt,
		SavedBy:  strings.TrimSpace(savedBy),
		Note:     note,
	}, true
}
