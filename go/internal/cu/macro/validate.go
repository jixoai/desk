package macro

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ValidName reports whether name is a legal macro name.
func ValidName(name string) bool { return namePattern.MatchString(name) }

type issueList struct{ items []Issue }

func (l *issueList) add(path, message string) {
	l.items = append(l.items, Issue{Path: path, Message: message})
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func decodeStrict(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != nil && err != io.EOF {
		return fmt.Errorf("trailing JSON content")
	} else if err == nil {
		return fmt.Errorf("trailing JSON content")
	}
	return nil
}

// ParseDraft validates and normalizes a macro document supplied by a user or a
// CLI file. Version and audit timestamps are assigned by the store.
func ParseDraft(raw []byte) (Document, error) {
	var document Document
	if err := decodeStrict(raw, &document); err != nil {
		return Document{}, &ValidationError{Issues: []Issue{{Path: "macro", Message: err.Error()}}}
	}
	if document.SchemaVersion != 0 && document.SchemaVersion != SchemaVersion {
		return Document{}, &ValidationError{Issues: []Issue{{Path: "schemaVersion", Message: fmt.Sprintf("must be %d", SchemaVersion)}}}
	}
	normalize(&document)
	issues := &issueList{}
	validateDocument(&document, false, issues)
	if len(issues.items) > 0 {
		return Document{}, &ValidationError{Issues: issues.items}
	}
	return document, nil
}

// ParseStored validates a persisted macro document, including metadata.
func ParseStored(raw []byte) (Document, error) {
	var document Document
	if err := decodeStrict(raw, &document); err != nil {
		return Document{}, &ValidationError{Issues: []Issue{{Path: "macro", Message: err.Error()}}}
	}
	if document.SchemaVersion != SchemaVersion {
		return Document{}, &ValidationError{Issues: []Issue{{Path: "schemaVersion", Message: fmt.Sprintf("must be %d", SchemaVersion)}}}
	}
	normalize(&document)
	issues := &issueList{}
	validateDocument(&document, true, issues)
	if len(issues.items) > 0 {
		return Document{}, &ValidationError{Issues: issues.items}
	}
	return document, nil
}

// ValidateDocument validates a macro assembled in memory.
func ValidateDocument(document Document) error {
	raw, err := json.Marshal(document)
	if err != nil {
		return err
	}
	_, err = ParseDraft(raw)
	return err
}

func normalize(document *Document) {
	document.SchemaVersion = SchemaVersion
	if document.Params == nil {
		document.Params = map[string]ParamSpec{}
	}
	if document.Preconditions == nil {
		document.Preconditions = []Condition{}
	}
	if document.Steps == nil {
		document.Steps = []Step{}
	}
	if document.Postconditions == nil {
		document.Postconditions = []Condition{}
	}
}

func validateDocument(document *Document, stored bool, issues *issueList) {
	if !ValidName(document.Name) {
		issues.add("name", "must use lowercase letters, digits, dots, underscores and hyphens, start with a letter or digit, and be at most 64 characters")
	}
	if utf8.RuneCountInString(document.Description) > MaxDescriptionLen {
		issues.add("description", fmt.Sprintf("must be at most %d characters", MaxDescriptionLen))
	}
	if stored {
		if document.Version < 1 {
			issues.add("version", "must be >= 1")
		}
		if document.CreatedAt < 0 {
			issues.add("createdAt", "must be a non-negative epoch-milliseconds number")
		}
		if document.UpdatedAt < 0 {
			issues.add("updatedAt", "must be a non-negative epoch-milliseconds number")
		}
		if strings.TrimSpace(document.UpdatedBy) == "" {
			issues.add("updatedBy", "must be a non-empty string")
		}
	}
	if len(document.Params) > MaxParams {
		issues.add("params", fmt.Sprintf("must contain at most %d parameters", MaxParams))
	}

	declared := make(map[string]ParamSpec, len(document.Params))
	for name, spec := range document.Params {
		path := "params." + name
		if !ValidName(name) {
			issues.add(path, "parameter name must use lowercase letters, digits, dots, underscores and hyphens, start with a letter or digit, and be at most 64 characters")
			continue
		}
		declared[name] = spec
		validateParamSpec(name, spec, path, issues)
	}

	refs := map[string]string{}
	if len(document.Preconditions) > 32 {
		issues.add("preconditions", "must contain at most 32 conditions")
	}
	for index := range document.Preconditions {
		path := fmt.Sprintf("preconditions[%d]", index)
		validateCondition(&document.Preconditions[index], path, declared, refs, "precondition", issues)
	}
	for index := range document.Postconditions {
		path := fmt.Sprintf("postconditions[%d]", index)
		validateCondition(&document.Postconditions[index], path, declared, refs, "postcondition", issues)
	}
	if len(document.Steps) == 0 {
		issues.add("steps", "must contain at least one step")
	}
	if len(document.Steps) > MaxSteps {
		issues.add("steps", fmt.Sprintf("must contain at most %d steps", MaxSteps))
	}
	counter := 0
	validateSteps(document.Steps, "steps", 1, 1, declared, refs, &counter, issues)

	names := make([]string, 0, len(refs))
	for name := range refs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		spec, exists := declared[name]
		if !exists {
			continue
		}
		if !spec.Required && spec.Default == nil {
			issues.add(refs[name], fmt.Sprintf("referenced parameter %q must be required or declare a default", name))
		}
	}
}

func validateParamSpec(name string, spec ParamSpec, path string, issues *issueList) {
	known := false
	for _, value := range ParamTypes {
		if spec.Type == value {
			known = true
			break
		}
	}
	if !known {
		issues.add(joinPath(path, "type"), fmt.Sprintf("must be one of %s", strings.Join(ParamTypes, ", ")))
		return
	}
	if utf8.RuneCountInString(spec.Description) > MaxDescriptionLen {
		issues.add(joinPath(path, "description"), fmt.Sprintf("must be at most %d characters", MaxDescriptionLen))
	}
	if spec.Required && spec.Default != nil {
		issues.add(joinPath(path, "default"), "a required parameter must not declare a default")
	}
	if spec.Default != nil {
		validateParamValue(spec, spec.Default, joinPath(path, "default"), issues)
	}
	numberLike := spec.Type == ParamInteger || spec.Type == ParamNumber
	if spec.Minimum != nil || spec.Maximum != nil {
		if !numberLike {
			issues.add(path, "minimum/maximum are only valid for integer and number parameters")
		} else {
			if spec.Minimum != nil && spec.Maximum != nil && *spec.Minimum > *spec.Maximum {
				issues.add(path, "minimum must not exceed maximum")
			}
		}
	}
	if spec.MinLength != nil || spec.MaxLength != nil {
		if spec.Type != ParamString && spec.Type != ParamEnum {
			issues.add(path, "minLength/maxLength are only valid for string and enum parameters")
		} else {
			if spec.MinLength != nil && *spec.MinLength < 0 {
				issues.add(joinPath(path, "minLength"), "must be >= 0")
			}
			if spec.MaxLength != nil && *spec.MaxLength < 0 {
				issues.add(joinPath(path, "maxLength"), "must be >= 0")
			}
			if spec.MinLength != nil && spec.MaxLength != nil && *spec.MinLength > *spec.MaxLength {
				issues.add(path, "minLength must not exceed maxLength")
			}
		}
	}
	if spec.Type == ParamEnum {
		if len(spec.Enum) == 0 {
			issues.add(joinPath(path, "enum"), "enum parameters require at least one value")
		}
		if len(spec.Enum) > MaxEnumValues {
			issues.add(joinPath(path, "enum"), fmt.Sprintf("must contain at most %d values", MaxEnumValues))
		}
		seen := map[string]bool{}
		for index, value := range spec.Enum {
			if strings.TrimSpace(value) == "" {
				issues.add(fmt.Sprintf("%s.enum[%d]", path, index), "must be a non-empty string")
				continue
			}
			if utf8.RuneCountInString(value) > MaxEnumValueLength {
				issues.add(fmt.Sprintf("%s.enum[%d]", path, index), fmt.Sprintf("must be at most %d characters", MaxEnumValueLength))
			}
			if seen[value] {
				issues.add(fmt.Sprintf("%s.enum[%d]", path, index), "duplicate enum value")
			}
			seen[value] = true
		}
	} else if len(spec.Enum) > 0 {
		issues.add(joinPath(path, "enum"), "enum values are only valid for enum parameters")
	}
	if (spec.Type == ParamPoint || spec.Type == ParamBBox) && (spec.Minimum != nil || spec.Maximum != nil || spec.MinLength != nil || spec.MaxLength != nil) {
		issues.add(path, "point/bbox parameters do not accept scalar constraints")
	}
}

// ValidateChoice checks one invocation value against a spec.
func ValidateChoice(spec ParamSpec, value any) error {
	issues := &issueList{}
	validateParamValue(spec, value, "value", issues)
	if len(issues.items) > 0 {
		return &ValidationError{Issues: issues.items}
	}
	return nil
}

func validateParamValue(spec ParamSpec, value any, path string, issues *issueList) {
	switch spec.Type {
	case ParamString:
		text, ok := value.(string)
		if !ok {
			issues.add(path, "must be a string")
			return
		}
		validateStringLength(spec, text, path, issues)
	case ParamEnum:
		text, ok := value.(string)
		if !ok {
			issues.add(path, "must be a string")
			return
		}
		validateStringLength(spec, text, path, issues)
		found := false
		for _, candidate := range spec.Enum {
			if candidate == text {
				found = true
				break
			}
		}
		if !found {
			issues.add(path, fmt.Sprintf("must be one of %s", strings.Join(spec.Enum, ", ")))
		}
	case ParamInteger:
		number, ok := integerValue(value)
		if !ok {
			issues.add(path, fmt.Sprintf("must be an exact integer between %d and %d", int64(-MaxExactInteger), int64(MaxExactInteger)))
			return
		}
		validateNumberRange(spec, number, path, issues)
	case ParamNumber:
		number, ok := asNumber(value)
		if !ok {
			issues.add(path, "must be a number")
			return
		}
		validateNumberRange(spec, number, path, issues)
	case ParamBoolean:
		if _, ok := value.(bool); !ok {
			issues.add(path, "must be a boolean")
		}
	case ParamPoint:
		switch typed := value.(type) {
		case map[string]any:
			validatePointObject(typed, path, issues)
		case Point:
			validatePointNumbers(typed.X, typed.Y, path, issues)
		default:
			issues.add(path, "must be an object with numeric x and y")
		}
	case ParamBBox:
		switch typed := value.(type) {
		case map[string]any:
			validateBBoxObject(typed, path, issues)
		case BBox:
			validateBBoxNumbers(typed.X, typed.Y, typed.W, typed.H, path, issues)
		default:
			issues.add(path, "must be an object with numeric x, y, w and h")
		}
	}
}

func validateStringLength(spec ParamSpec, text, path string, issues *issueList) {
	length := utf8.RuneCountInString(text)
	if spec.MinLength != nil && length < *spec.MinLength {
		issues.add(path, fmt.Sprintf("must be at least %d characters", *spec.MinLength))
	}
	if spec.MaxLength != nil && length > *spec.MaxLength {
		issues.add(path, fmt.Sprintf("must be at most %d characters", *spec.MaxLength))
	}
	if length > MaxTextLength {
		issues.add(path, fmt.Sprintf("must be at most %d characters", MaxTextLength))
	}
}

func validateNumberRange(spec ParamSpec, number float64, path string, issues *issueList) {
	if spec.Minimum != nil && number < *spec.Minimum {
		issues.add(path, fmt.Sprintf("must be >= %v", *spec.Minimum))
	}
	if spec.Maximum != nil && number > *spec.Maximum {
		issues.add(path, fmt.Sprintf("must be <= %v", *spec.Maximum))
	}
}

func validatePointObject(object map[string]any, path string, issues *issueList) {
	for _, key := range []string{"x", "y"} {
		value, exists := object[key]
		if !exists {
			issues.add(joinPath(path, key), "is required")
			continue
		}
		number, ok := asNumber(value)
		if !ok {
			issues.add(joinPath(path, key), "must be a number")
			continue
		}
		if number < 0 || number > 1 {
			issues.add(joinPath(path, key), "must be between 0 and 1")
		}
	}
	for key := range object {
		if key != "x" && key != "y" {
			issues.add(joinPath(path, key), fmt.Sprintf("unknown field %q; allowed: x, y", key))
		}
	}
}

func validateBBoxObject(object map[string]any, path string, issues *issueList) {
	var values [4]float64
	present := [4]bool{}
	for index, key := range []string{"x", "y", "w", "h"} {
		value, exists := object[key]
		if !exists {
			issues.add(joinPath(path, key), "is required")
			continue
		}
		number, ok := asNumber(value)
		if !ok {
			issues.add(joinPath(path, key), "must be a number")
			continue
		}
		values[index] = number
		present[index] = true
	}
	for key := range object {
		switch key {
		case "x", "y", "w", "h":
		default:
			issues.add(joinPath(path, key), fmt.Sprintf("unknown field %q; allowed: x, y, w, h", key))
		}
	}
	if !present[0] || !present[1] || !present[2] || !present[3] {
		return
	}
	if values[0] < 0 || values[1] < 0 || values[2] <= 0 || values[3] <= 0 {
		issues.add(path, "must be a non-empty normalized rectangle")
		return
	}
	if values[0]+values[2] > 1+1e-9 || values[1]+values[3] > 1+1e-9 {
		issues.add(path, "must stay inside the normalized 0..1 window bounds")
	}
}

func validatePointNumbers(x, y float64, path string, issues *issueList) {
	for _, value := range []float64{x, y} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 1 {
			issues.add(path, "point coordinates must be finite numbers between 0 and 1")
			return
		}
	}
}

func validateBBoxNumbers(x, y, w, h float64, path string, issues *issueList) {
	if math.IsNaN(x) || math.IsInf(x, 0) || math.IsNaN(y) || math.IsInf(y, 0) ||
		math.IsNaN(w) || math.IsInf(w, 0) || math.IsNaN(h) || math.IsInf(h, 0) {
		issues.add(path, "rectangle coordinates must be finite numbers")
		return
	}
	if x < 0 || y < 0 || w <= 0 || h <= 0 {
		issues.add(path, "must be a non-empty normalized rectangle")
		return
	}
	if x+w > 1+1e-9 || y+h > 1+1e-9 {
		issues.add(path, "must stay inside the normalized 0..1 window bounds")
	}
}

func asNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

// exactInteger reports whether value is integral and within the range float64
// represents exactly (|value| <= 2^53), so int conversion cannot wrap.
func exactInteger(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) &&
		value == math.Trunc(value) && value >= -MaxExactInteger && value <= MaxExactInteger
}

// integerValue validates the raw numeric representation, not just its float64
// approximation: a JSON literal such as 9007199254740993 parses to 2^53 and
// would silently change on int conversion. json.Number is parsed textually and
// round-tripped through float64 to prove the value is exact.
func integerValue(value any) (float64, bool) {
	if literal, ok := value.(json.Number); ok {
		text := literal.String()
		if parsed, err := strconv.ParseInt(text, 10, 64); err == nil {
			converted := float64(parsed)
			if int64(converted) != parsed || converted < -MaxExactInteger || converted > MaxExactInteger {
				return 0, false
			}
			return converted, true
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil || !exactInteger(parsed) {
			return 0, false
		}
		return parsed, true
	}
	number, ok := asNumber(value)
	if !ok || !exactInteger(number) {
		return 0, false
	}
	return number, true
}

// repeatUpperBound returns the largest repeat count the step can execute at
// runtime. times_param is bounded by the declared maximum (or the DSL hard
// limit when the parameter does not declare one).
func repeatUpperBound(step *Step, declared map[string]ParamSpec) int {
	if step.Times != nil {
		if *step.Times < 1 {
			return 1
		}
		if *step.Times > MaxRepeatTimes {
			return MaxRepeatTimes
		}
		return *step.Times
	}
	if step.TimesParam != "" {
		if spec, exists := declared[step.TimesParam]; exists && spec.Maximum != nil {
			maximum := *spec.Maximum
			if !math.IsNaN(maximum) && !math.IsInf(maximum, 0) && maximum >= 1 && maximum < float64(MaxRepeatTimes) {
				return int(math.Floor(maximum))
			}
		}
		return MaxRepeatTimes
	}
	return 1
}

func saturatingMultiply(left, right int) int {
	if left <= 0 || right <= 0 {
		return 0
	}
	if left > MaxTotalActions || right > MaxTotalActions || left > MaxTotalActions/right {
		return MaxTotalActions + 1
	}
	return left * right
}

func addExpandedActions(counter *int, count int, path string, issues *issueList) {
	if *counter > MaxTotalActions || count <= 0 {
		return
	}
	if count > MaxTotalActions-*counter {
		*counter = MaxTotalActions + 1
		issues.add(path, fmt.Sprintf("must expand to at most %d actions", MaxTotalActions))
		return
	}
	*counter += count
}

func validateSteps(steps []Step, path string, depth, multiplier int, declared map[string]ParamSpec, refs map[string]string, counter *int, issues *issueList) {
	if depth > MaxStepDepth {
		issues.add(path, fmt.Sprintf("nesting must be at most %d levels", MaxStepDepth))
		return
	}
	for index := range steps {
		stepPath := fmt.Sprintf("%s[%d]", path, index)
		validateStep(&steps[index], stepPath, depth, multiplier, declared, refs, counter, issues)
	}
}

func validateStep(step *Step, path string, depth, multiplier int, declared map[string]ParamSpec, refs map[string]string, counter *int, issues *issueList) {
	switch step.Kind {
	case StepAction:
		rejectStepFields(step, path, issues, "action", "wait_ms", "times", "times_param", "steps", "else", "condition", "timeout_ms", "poll_ms")
		if step.Action == nil {
			issues.add(joinPath(path, "action"), "is required")
			return
		}
		addExpandedActions(counter, multiplier, path, issues)
		validateAction(step.Action, joinPath(path, "action"), declared, refs, issues)
	case StepWait:
		rejectStepFields(step, path, issues, "wait_ms", "action", "times", "times_param", "steps", "else", "condition", "timeout_ms", "poll_ms")
		if step.WaitMS == nil {
			issues.add(joinPath(path, "wait_ms"), "is required")
			return
		}
		if *step.WaitMS < 0 || *step.WaitMS > MaxWaitMS {
			issues.add(joinPath(path, "wait_ms"), fmt.Sprintf("must be between 0 and %d", MaxWaitMS))
		}
	case StepRepeat:
		rejectStepFields(step, path, issues, "steps", "times", "times_param", "action", "wait_ms", "else", "condition", "timeout_ms", "poll_ms")
		if len(step.Steps) == 0 {
			issues.add(joinPath(path, "steps"), "repeat requires at least one nested step")
		}
		if step.Times != nil && step.TimesParam != "" {
			issues.add(path, "repeat accepts either times or times_param, not both")
		}
		if step.Times == nil && step.TimesParam == "" {
			issues.add(path, "repeat requires times or times_param")
		}
		if step.Times != nil && (*step.Times < 1 || *step.Times > MaxRepeatTimes) {
			issues.add(joinPath(path, "times"), fmt.Sprintf("must be between 1 and %d", MaxRepeatTimes))
		}
		if step.TimesParam != "" {
			recordParamRef(refs, joinPath(path, "times_param"), step.TimesParam)
			spec, exists := declared[step.TimesParam]
			if !exists {
				issues.add(joinPath(path, "times_param"), fmt.Sprintf("references unknown parameter %q", step.TimesParam))
			} else if spec.Type != ParamInteger {
				issues.add(joinPath(path, "times_param"), "must reference an integer parameter")
			}
		}
		repeatMultiplier := saturatingMultiply(multiplier, repeatUpperBound(step, declared))
		validateSteps(step.Steps, joinPath(path, "steps"), depth+1, repeatMultiplier, declared, refs, counter, issues)
	case StepIf:
		rejectStepFields(step, path, issues, "condition", "steps", "else", "action", "wait_ms", "times", "times_param", "timeout_ms", "poll_ms")
		if step.Condition == nil {
			issues.add(joinPath(path, "condition"), "is required")
			return
		}
		validateCondition(step.Condition, joinPath(path, "condition"), declared, refs, "if", issues)
		if len(step.Steps) == 0 {
			issues.add(joinPath(path, "steps"), "if requires at least one nested step")
		}
		validateSteps(step.Steps, joinPath(path, "steps"), depth+1, multiplier, declared, refs, counter, issues)
		validateSteps(step.Else, joinPath(path, "else"), depth+1, multiplier, declared, refs, counter, issues)
	case StepWaitUntil:
		rejectStepFields(step, path, issues, "condition", "timeout_ms", "poll_ms", "action", "wait_ms", "times", "times_param", "steps", "else")
		if step.Condition == nil {
			issues.add(joinPath(path, "condition"), "is required")
			return
		}
		validateCondition(step.Condition, joinPath(path, "condition"), declared, refs, "wait_until", issues)
		if step.TimeoutMS != nil && (*step.TimeoutMS < 1 || *step.TimeoutMS > MaxConditionWaitMS) {
			issues.add(joinPath(path, "timeout_ms"), fmt.Sprintf("must be between 1 and %d", MaxConditionWaitMS))
		}
		if step.PollMS != nil && (*step.PollMS < MinPollMS || *step.PollMS > MaxPollMS) {
			issues.add(joinPath(path, "poll_ms"), fmt.Sprintf("must be between %d and %d", MinPollMS, MaxPollMS))
		}
	default:
		issues.add(joinPath(path, "kind"), fmt.Sprintf("unknown step kind %q; allowed: action, wait, repeat, if, wait_until", step.Kind))
	}
}

func rejectStepFields(step *Step, path string, issues *issueList, allowed ...string) {
	known := map[string]bool{}
	for _, key := range allowed {
		known[key] = true
	}
	present := map[string]bool{
		"action": step.Action != nil, "wait_ms": step.WaitMS != nil,
		"times": step.Times != nil, "times_param": step.TimesParam != "",
		"steps": len(step.Steps) > 0, "else": len(step.Else) > 0,
		"condition": step.Condition != nil, "timeout_ms": step.TimeoutMS != nil,
		"poll_ms": step.PollMS != nil,
	}
	keys := make([]string, 0, len(present))
	for key := range present {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if present[key] && !known[key] {
			issues.add(joinPath(path, key), "is not valid for this step kind")
		}
	}
}

func validateAction(action *Action, path string, declared map[string]ParamSpec, refs map[string]string, issues *issueList) {
	switch action.Type {
	case ActionClick:
		rejectActionFields(action, path, issues, "type", "target", "button", "click_count")
		if action.Target == nil {
			issues.add(joinPath(path, "target"), "click requires a target")
		} else {
			validateTarget(action.Target, joinPath(path, "target"), declared, refs, false, issues)
		}
		switch action.Button {
		case "", "left", "right", "middle":
		default:
			issues.add(joinPath(path, "button"), `must be "left", "right" or "middle"`)
		}
		if action.ClickCount != nil && (*action.ClickCount < 1 || *action.ClickCount > 3) {
			issues.add(joinPath(path, "click_count"), "must be between 1 and 3")
		}
	case ActionTypeText:
		rejectActionFields(action, path, issues, "type", "target", "text", "text_param")
		if action.Text != "" && action.TextParam != "" {
			issues.add(path, "type_text accepts either text or text_param, not both")
		}
		if action.Text == "" && action.TextParam == "" {
			issues.add(path, "type_text requires text or text_param")
		}
		if action.Text != "" {
			if utf8.RuneCountInString(action.Text) > MaxTextLength {
				issues.add(joinPath(path, "text"), fmt.Sprintf("must be at most %d characters", MaxTextLength))
			}
		}
		if action.TextParam != "" {
			recordParamRef(refs, joinPath(path, "text_param"), action.TextParam)
			spec, exists := declared[action.TextParam]
			if !exists {
				issues.add(joinPath(path, "text_param"), fmt.Sprintf("references unknown parameter %q", action.TextParam))
			} else if spec.Type != ParamString && spec.Type != ParamEnum {
				issues.add(joinPath(path, "text_param"), "must reference a string or enum parameter")
			}
		}
		if action.Target != nil {
			validateTarget(action.Target, joinPath(path, "target"), declared, refs, false, issues)
		}
	case ActionPress:
		rejectActionFields(action, path, issues, "type", "keys")
		if len(action.Keys) != 1 {
			issues.add(joinPath(path, "keys"), "press requires exactly one key")
		}
		validateKeys(action.Keys, joinPath(path, "keys"), issues)
	case ActionHotkey:
		rejectActionFields(action, path, issues, "type", "keys")
		if len(action.Keys) < 2 {
			issues.add(joinPath(path, "keys"), "hotkey requires at least two keys")
		}
		validateKeys(action.Keys, joinPath(path, "keys"), issues)
	case ActionScroll:
		rejectActionFields(action, path, issues, "type", "target", "direction", "amount")
		if action.Target == nil {
			issues.add(joinPath(path, "target"), "scroll requires a target")
		} else {
			validateTarget(action.Target, joinPath(path, "target"), declared, refs, false, issues)
		}
		switch action.Direction {
		case "up", "down", "left", "right":
		default:
			issues.add(joinPath(path, "direction"), `must be "up", "down", "left" or "right"`)
		}
		if action.Amount == nil || *action.Amount < 1 || *action.Amount > 50 {
			issues.add(joinPath(path, "amount"), "must be between 1 and 50")
		}
	case ActionDrag:
		rejectActionFields(action, path, issues, "type", "from", "to", "duration_ms")
		if action.From == nil {
			issues.add(joinPath(path, "from"), "drag requires from")
		} else {
			validateTarget(action.From, joinPath(path, "from"), declared, refs, true, issues)
		}
		if action.To == nil {
			issues.add(joinPath(path, "to"), "drag requires to")
		} else {
			validateTarget(action.To, joinPath(path, "to"), declared, refs, true, issues)
		}
		if action.DurationMS != nil && (*action.DurationMS < 0 || *action.DurationMS > MaxDragDurationMS) {
			issues.add(joinPath(path, "duration_ms"), fmt.Sprintf("must be between 0 and %d", MaxDragDurationMS))
		}
	default:
		issues.add(joinPath(path, "type"), fmt.Sprintf("unknown action type %q; allowed: click, type_text, press, hotkey, scroll, drag", action.Type))
	}
}

func rejectActionFields(action *Action, path string, issues *issueList, allowed ...string) {
	known := map[string]bool{}
	for _, key := range allowed {
		known[key] = true
	}
	present := map[string]bool{
		"target": action.Target != nil, "button": action.Button != "",
		"click_count": action.ClickCount != nil, "text": action.Text != "",
		"text_param": action.TextParam != "", "keys": len(action.Keys) > 0,
		"direction": action.Direction != "", "amount": action.Amount != nil,
		"from": action.From != nil, "to": action.To != nil,
		"duration_ms": action.DurationMS != nil,
	}
	keys := make([]string, 0, len(present))
	for key := range present {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if present[key] && !known[key] {
			issues.add(joinPath(path, key), "is not valid for this action type")
		}
	}
}

func validateKeys(keys []string, path string, issues *issueList) {
	seen := map[string]bool{}
	for index, key := range keys {
		trimmed := strings.TrimSpace(key)
		if trimmed == "" {
			issues.add(fmt.Sprintf("%s[%d]", path, index), "must be a non-empty key name")
			continue
		}
		if trimmed != key {
			issues.add(fmt.Sprintf("%s[%d]", path, index), "must not have leading or trailing whitespace")
		}
		if seen[trimmed] {
			issues.add(fmt.Sprintf("%s[%d]", path, index), "duplicate key")
		}
		seen[trimmed] = true
	}
}

func recordParamRef(refs map[string]string, path, name string) {
	if _, exists := refs[name]; !exists {
		refs[name] = path
	}
}

func validateTarget(target *Target, path string, declared map[string]ParamSpec, refs map[string]string, wantPoint bool, issues *issueList) {
	if target.Space == "pixels" {
		issues.add(joinPath(path, "space"), "absolute pixel targets are not allowed in production macros; use normalized_0_1 or a parameter")
		return
	}
	switch target.Kind {
	case "normalized":
		if target.Space != "" && target.Space != "normalized_0_1" {
			issues.add(joinPath(path, "space"), `must be "normalized_0_1"`)
		}
		if target.X == nil || target.Y == nil {
			issues.add(path, "normalized targets require x and y")
			return
		}
		if (target.W == nil) != (target.H == nil) {
			issues.add(path, "normalized targets require both w and h, or neither for a point")
			return
		}
		if wantPoint && target.W != nil {
			issues.add(path, "requires a point target (no w/h)")
			return
		}
		if !finite(*target.X) || !finite(*target.Y) {
			issues.add(path, "coordinates must be finite numbers")
			return
		}
		if *target.X < 0 || *target.X > 1 || *target.Y < 0 || *target.Y > 1 {
			issues.add(path, "point must stay inside the normalized 0..1 window bounds")
		}
		if target.W != nil && target.H != nil {
			if !finite(*target.W) || !finite(*target.H) {
				issues.add(path, "coordinates must be finite numbers")
				return
			}
			if *target.W <= 0 || *target.H <= 0 {
				issues.add(path, "width and height must be positive")
				return
			}
			if *target.X+*target.W > 1+1e-9 || *target.Y+*target.H > 1+1e-9 {
				issues.add(path, "box must stay inside the normalized 0..1 window bounds")
			}
		}
	case "param":
		if target.Param == "" {
			issues.add(joinPath(path, "param"), "is required")
			return
		}
		recordParamRef(refs, joinPath(path, "param"), target.Param)
		spec, exists := declared[target.Param]
		if !exists {
			issues.add(joinPath(path, "param"), fmt.Sprintf("references unknown parameter %q", target.Param))
			return
		}
		if spec.Type != ParamPoint && spec.Type != ParamBBox {
			issues.add(joinPath(path, "param"), "must reference a point or bbox parameter")
		}
		if wantPoint && spec.Type != ParamPoint {
			issues.add(joinPath(path, "param"), "must reference a point parameter")
		}
		if target.X != nil || target.Y != nil || target.W != nil || target.H != nil {
			issues.add(path, "parameterized targets do not accept literal coordinates")
		}
		if target.Space != "" && target.Space != "normalized_0_1" {
			issues.add(joinPath(path, "space"), `must be "normalized_0_1"`)
		}
	case "ref":
		if target.Ref == "" {
			issues.add(joinPath(path, "ref"), "is required")
		}
		if target.X != nil || target.Y != nil || target.W != nil || target.H != nil || target.Param != "" {
			issues.add(path, "ref targets do not accept coordinates or parameters")
		}
	default:
		issues.add(joinPath(path, "kind"), `must be "normalized", "param" or "ref"`)
	}
}

func finite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }

// validatePixelBBox requires an explicit rectangle: a point (x/y without w/h)
// would silently degrade into a 1x1 sample, which is not the documented
// "compare this area" semantics.
func validatePixelBBox(target *Target, path string, declared map[string]ParamSpec, issues *issueList) {
	switch target.Kind {
	case "normalized":
		if target.W == nil || target.H == nil {
			issues.add(path, "pixel conditions require an explicit rectangle with w and h; point targets are not allowed")
			return
		}
		if *target.W <= 0 || *target.H <= 0 {
			issues.add(path, "pixel condition rectangle width and height must be positive")
		}
	case "param":
		if spec, exists := declared[target.Param]; exists && spec.Type != ParamBBox {
			issues.add(joinPath(path, "param"), "pixel conditions require a bbox parameter")
		}
	case "ref":
		issues.add(joinPath(path, "kind"), "pixel conditions do not support semantic ref bboxes in this slice")
	}
}

// ValidateDocumentKeys validates press/hotkey key names with the platform key
// validator. A nil validator fails closed for documents that contain keys.
func ValidateDocumentKeys(document Document, validator KeyValidator) error {
	issues := &issueList{}
	validateStepKeys(document.Steps, "steps", validator, issues)
	if len(issues.items) > 0 {
		return &ValidationError{Issues: issues.items}
	}
	return nil
}

// ParseDraftWithKeys validates a draft and its platform key names.
func ParseDraftWithKeys(raw []byte, validator KeyValidator) (Document, error) {
	document, err := ParseDraft(raw)
	if err != nil {
		return Document{}, err
	}
	if err := ValidateDocumentKeys(document, validator); err != nil {
		return Document{}, err
	}
	return document, nil
}

func validateStepKeys(steps []Step, path string, validator KeyValidator, issues *issueList) {
	for index := range steps {
		step := &steps[index]
		stepPath := fmt.Sprintf("%s[%d]", path, index)
		switch step.Kind {
		case StepAction:
			if step.Action == nil {
				continue
			}
			if step.Action.Type != ActionPress && step.Action.Type != ActionHotkey {
				continue
			}
			if len(step.Action.Keys) == 0 {
				continue
			}
			keysPath := joinPath(stepPath, "action") + ".keys"
			if validator == nil {
				issues.add(keysPath, "cannot validate key names because the input backend does not support key validation")
				continue
			}
			if err := validator.ValidateKeys(step.Action.Keys); err != nil {
				issues.add(keysPath, err.Error())
			}
		case StepRepeat:
			validateStepKeys(step.Steps, joinPath(stepPath, "steps"), validator, issues)
		case StepIf:
			validateStepKeys(step.Steps, joinPath(stepPath, "steps"), validator, issues)
			validateStepKeys(step.Else, joinPath(stepPath, "else"), validator, issues)
		}
	}
}

func validateCondition(condition *Condition, path string, declared map[string]ParamSpec, refs map[string]string, context string, issues *issueList) {
	pixelKind := condition.Kind == ConditionPixelDiff || condition.Kind == ConditionPixelSame
	if pixelKind && context != "postcondition" && context != "wait_until" {
		issues.add(joinPath(path, "kind"), "pixel assertions require a captured baseline and are only valid in postconditions or wait_until")
	}
	switch condition.Kind {
	case ConditionWindow:
		validateWindowCondition(condition, path, issues)
	case ConditionProfile:
		rejectConditionExtra(condition, path, issues, "kind", "value")
		value, ok := condition.Value.(string)
		if !ok || strings.TrimSpace(value) == "" {
			issues.add(joinPath(path, "value"), "must be a non-empty profile id string")
		}
	case ConditionParam:
		rejectConditionExtra(condition, path, issues, "kind", "param", "op", "value")
		var spec ParamSpec
		specExists := false
		if condition.Param == "" {
			issues.add(joinPath(path, "param"), "is required")
		} else {
			recordParamRef(refs, joinPath(path, "param"), condition.Param)
			if declaredSpec, exists := declared[condition.Param]; !exists {
				issues.add(joinPath(path, "param"), fmt.Sprintf("references unknown parameter %q", condition.Param))
			} else {
				spec = declaredSpec
				specExists = true
			}
		}
		switch condition.Op {
		case "equals", "contains", "min", "max", "one_of":
		default:
			issues.add(joinPath(path, "op"), `must be "equals", "contains", "min", "max" or "one_of"`)
		}
		if specExists {
			switch condition.Op {
			case "min", "max":
				if spec.Type != ParamInteger && spec.Type != ParamNumber {
					issues.add(joinPath(path, "op"), "min/max require an integer or number parameter")
				}
			case "contains":
				if spec.Type != ParamString && spec.Type != ParamEnum {
					issues.add(joinPath(path, "op"), "contains requires a string or enum parameter")
				}
			case "equals", "one_of":
				if spec.Type == ParamPoint || spec.Type == ParamBBox {
					issues.add(joinPath(path, "op"), "equals/one_of do not support point or bbox parameters")
				}
			}
		}
		if condition.Value == nil {
			issues.add(joinPath(path, "value"), "is required")
		} else {
			if condition.Op == "min" || condition.Op == "max" {
				if _, ok := asNumber(condition.Value); !ok {
					issues.add(joinPath(path, "value"), "must be a number for min/max")
				}
			}
			if condition.Op == "one_of" {
				if _, ok := condition.Value.([]any); !ok {
					issues.add(joinPath(path, "value"), "must be an array for one_of")
				}
			}
		}
	case ConditionPixelDiff, ConditionPixelSame:
		rejectConditionExtra(condition, path, issues, "kind", "bbox", "min_changed_ratio")
		if condition.BBox != nil {
			validateTarget(condition.BBox, joinPath(path, "bbox"), declared, refs, false, issues)
			validatePixelBBox(condition.BBox, joinPath(path, "bbox"), declared, issues)
		}
		if condition.MinChangedRatio != nil && (*condition.MinChangedRatio < 0 || *condition.MinChangedRatio > 1) {
			issues.add(joinPath(path, "min_changed_ratio"), "must be between 0 and 1")
		}
	default:
		issues.add(joinPath(path, "kind"), fmt.Sprintf("unknown condition kind %q; allowed: window, profile, param, pixel_changed, pixel_unchanged", condition.Kind))
	}
}

func validateWindowCondition(condition *Condition, path string, issues *issueList) {
	rejectConditionExtra(condition, path, issues, "kind", "field", "value")
	switch condition.Field {
	case "exe_equals", "class_equals", "title_contains":
		if value, ok := condition.Value.(string); !ok || strings.TrimSpace(value) == "" {
			issues.add(joinPath(path, "value"), "must be a non-empty string")
		}
	case "foreground":
		if _, ok := condition.Value.(bool); !ok {
			issues.add(joinPath(path, "value"), "must be a boolean")
		}
	case "width_min", "height_min":
		number, ok := asNumber(condition.Value)
		if !ok || number < 0 {
			issues.add(joinPath(path, "value"), "must be a non-negative number")
		}
	default:
		issues.add(joinPath(path, "field"), `must be "exe_equals", "class_equals", "title_contains", "foreground", "width_min" or "height_min"`)
	}
}

func rejectConditionExtra(condition *Condition, path string, issues *issueList, allowed ...string) {
	known := map[string]bool{}
	for _, key := range allowed {
		known[key] = true
	}
	present := map[string]bool{
		"field": condition.Field != "", "value": condition.Value != nil,
		"param": condition.Param != "", "op": condition.Op != "",
		"bbox": condition.BBox != nil, "min_changed_ratio": condition.MinChangedRatio != nil,
	}
	keys := make([]string, 0, len(present))
	for key := range present {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if present[key] && !known[key] {
			issues.add(joinPath(path, key), "is not valid for this condition kind")
		}
	}
}
