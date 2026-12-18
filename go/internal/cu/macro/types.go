// Package macro implements the parameterized macro DSL, storage and validation
// used by the desk_macro action backend.
//
// A macro is a recipe: typed parameters, real preconditions, steps that reuse
// the CU action primitives, and postconditions. It never calls a model, never
// runs OCR, and never accepts absolute pixel coordinates: targets are either
// window-relative normalized boxes or parameterized boxes/points. There is no
// coordinate-recording import path.
package macro

// SchemaVersion is the frozen macro document schema.
const SchemaVersion = 1

// Limits keep one macro bounded and its execution predictable.
const (
	MaxParams          = 32
	MaxSteps           = 64
	MaxTotalActions    = 128
	MaxStepDepth       = 8
	MaxDescriptionLen  = 500
	MaxTextLength      = 64 << 10
	MaxWaitMS          = 30000
	MaxRepeatTimes     = 20
	MaxPollMS          = 5000
	MinPollMS          = 50
	MaxConditionWaitMS = 30000
	MaxDragDurationMS  = 60000
	MaxEnumValues      = 64
	MaxEnumValueLength = 256
	// MaxExactInteger is the largest integer a float64 represents exactly.
	// Integer parameters are bounded by it so JSON numbers never truncate.
	MaxExactInteger = 1 << 53
)

// KeyValidator rejects unknown key names before a macro is saved. Fail closed
// when a document contains press/hotkey steps and no validator is available.
type KeyValidator interface {
	ValidateKeys(keys []string) error
}

// Param types.
const (
	ParamString  = "string"
	ParamInteger = "integer"
	ParamNumber  = "number"
	ParamBoolean = "boolean"
	ParamEnum    = "enum"
	ParamPoint   = "point"
	ParamBBox    = "bbox"
)

// ParamTypes is the closed set accepted by the DSL.
var ParamTypes = []string{ParamString, ParamInteger, ParamNumber, ParamBoolean, ParamEnum, ParamPoint, ParamBBox}

// Step kinds.
const (
	StepAction    = "action"
	StepWait      = "wait"
	StepRepeat    = "repeat"
	StepIf        = "if"
	StepWaitUntil = "wait_until"
)

// Action primitive types. These mirror the frozen act action types; meta.wait is
// represented by the wait step instead of an action.
const (
	ActionClick    = "click"
	ActionTypeText = "type_text"
	ActionPress    = "press"
	ActionHotkey   = "hotkey"
	ActionScroll   = "scroll"
	ActionDrag     = "drag"
)

// Condition kinds.
const (
	ConditionWindow    = "window"
	ConditionProfile   = "profile"
	ConditionParam     = "param"
	ConditionPixelDiff = "pixel_changed"
	ConditionPixelSame = "pixel_unchanged"
)

// Document is one parameterized macro and its audit metadata.
type Document struct {
	SchemaVersion  int                  `json:"schemaVersion"`
	Name           string               `json:"name"`
	Version        int                  `json:"version"`
	Description    string               `json:"description"`
	Params         map[string]ParamSpec `json:"params"`
	Preconditions  []Condition          `json:"preconditions"`
	Steps          []Step               `json:"steps"`
	Postconditions []Condition          `json:"postconditions"`
	CreatedAt      float64              `json:"createdAt"`
	UpdatedAt      float64              `json:"updatedAt"`
	UpdatedBy      string               `json:"updatedBy"`
}

// ParamSpec declares one invocation parameter.
type ParamSpec struct {
	Type        string   `json:"type"`
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	MinLength   *int     `json:"minLength,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Target is a window-relative normalized box/point, a parameter reference, or a
// semantic element reference. Absolute pixel targets are rejected by validation.
type Target struct {
	Kind  string   `json:"kind"` // normalized | param | ref
	Space string   `json:"space,omitempty"`
	X     *float64 `json:"x,omitempty"`
	Y     *float64 `json:"y,omitempty"`
	W     *float64 `json:"w,omitempty"`
	H     *float64 `json:"h,omitempty"`
	Param string   `json:"param,omitempty"`
	Ref   string   `json:"ref,omitempty"`
}

// Action is one input primitive inside a step.
type Action struct {
	Type       string   `json:"type"`
	Target     *Target  `json:"target,omitempty"`
	Button     string   `json:"button,omitempty"`
	ClickCount *int     `json:"click_count,omitempty"`
	Text       string   `json:"text,omitempty"`
	TextParam  string   `json:"text_param,omitempty"`
	Keys       []string `json:"keys,omitempty"`
	Direction  string   `json:"direction,omitempty"`
	Amount     *int     `json:"amount,omitempty"`
	From       *Target  `json:"from,omitempty"`
	To         *Target  `json:"to,omitempty"`
	DurationMS *int     `json:"duration_ms,omitempty"`
}

// Condition is a verifiable assertion. Pixel conditions compare against a
// captured baseline; state conditions read the live window/profile/params.
type Condition struct {
	Kind            string   `json:"kind"`
	Field           string   `json:"field,omitempty"`
	Value           any      `json:"value,omitempty"`
	Param           string   `json:"param,omitempty"`
	Op              string   `json:"op,omitempty"`
	BBox            *Target  `json:"bbox,omitempty"`
	MinChangedRatio *float64 `json:"min_changed_ratio,omitempty"`
}

// Step is one recipe step. Kind selects which fields are meaningful; validation
// rejects fields that do not belong to the kind.
type Step struct {
	Kind       string     `json:"kind"`
	Action     *Action    `json:"action,omitempty"`
	WaitMS     *int       `json:"wait_ms,omitempty"`
	Times      *int       `json:"times,omitempty"`
	TimesParam string     `json:"times_param,omitempty"`
	Steps      []Step     `json:"steps,omitempty"`
	Else       []Step     `json:"else,omitempty"`
	Condition  *Condition `json:"condition,omitempty"`
	TimeoutMS  *int       `json:"timeout_ms,omitempty"`
	PollMS     *int       `json:"poll_ms,omitempty"`
}

// Issue is one validation problem with a JSON path.
type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// ValidationError carries every issue found in one pass.
type ValidationError struct {
	Issues []Issue
}

func (e *ValidationError) Error() string {
	if len(e.Issues) == 0 {
		return "macro validation failed"
	}
	message := "macro validation failed: "
	for index, issue := range e.Issues {
		if index > 0 {
			message += "; "
		}
		message += issue.Path + ": " + issue.Message
	}
	return message
}

// NotFoundError is a missing macro name.
type NotFoundError struct{ Name string }

func (e *NotFoundError) Error() string { return "macro not found: " + e.Name }
