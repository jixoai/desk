package macro

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
)

// Invocation is the `action.macro` payload: a name and raw parameter values.
type Invocation struct {
	Name   string                     `json:"name"`
	Params map[string]json.RawMessage `json:"params"`
}

// ParseInvocation strictly decodes `action.macro`.
func ParseInvocation(raw json.RawMessage) (Invocation, error) {
	var invocation Invocation
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&invocation); err != nil {
		return Invocation{}, fmt.Errorf("macro invocation is invalid: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != nil && err != io.EOF {
		return Invocation{}, fmt.Errorf("macro invocation has trailing content")
	} else if err == nil {
		return Invocation{}, fmt.Errorf("macro invocation has trailing content")
	}
	invocation.Name = strings.TrimSpace(invocation.Name)
	if !ValidName(invocation.Name) {
		return Invocation{}, fmt.Errorf("macro.name must be a valid lowercase macro name")
	}
	if invocation.Params == nil {
		invocation.Params = map[string]json.RawMessage{}
	}
	return invocation, nil
}

// Values are resolved invocation parameters. Numbers are normalized to int or
// float64, points/boxes to Point/BBox so the engine never re-parses JSON.
type Values map[string]any

// Point is a normalized 0..1 point.
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// BBox is a normalized 0..1 rectangle.
type BBox struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// Resolve validates provided values against the macro schema, applies defaults
// and returns canonical values. Unknown parameters are rejected.
func Resolve(document Document, provided map[string]json.RawMessage) (Values, error) {
	issues := &issueList{}
	values := Values{}
	provided = nonNilParams(provided)

	names := make([]string, 0, len(document.Params))
	for name := range document.Params {
		names = append(names, name)
	}
	sort.Strings(names)

	unknown := make([]string, 0)
	for name := range provided {
		if _, exists := document.Params[name]; !exists {
			unknown = append(unknown, name)
		}
	}
	sort.Strings(unknown)
	for _, name := range unknown {
		issues.add("params."+name, fmt.Sprintf("unknown parameter %q", name))
	}

	for _, name := range names {
		spec := document.Params[name]
		path := "params." + name
		raw, supplied := provided[name]
		if supplied {
			decoded, err := decodeValue(raw)
			if err != nil {
				issues.add(path, "must be valid JSON: "+err.Error())
				continue
			}
			if decoded == nil {
				supplied = false
			} else {
				validateParamValue(spec, decoded, path, issues)
				canonical, ok := canonicalValue(spec, decoded)
				if ok {
					values[name] = canonical
				}
				continue
			}
		}
		if !supplied {
			switch {
			case spec.Default != nil:
				validateParamValue(spec, spec.Default, path, issues)
				canonical, ok := canonicalValue(spec, spec.Default)
				if ok {
					values[name] = canonical
				}
			case spec.Required:
				issues.add(path, "is required")
			}
		}
	}
	if len(issues.items) > 0 {
		return nil, &ValidationError{Issues: issues.items}
	}
	return values, nil
}

func nonNilParams(provided map[string]json.RawMessage) map[string]json.RawMessage {
	if provided == nil {
		return map[string]json.RawMessage{}
	}
	return provided
}

func decodeValue(raw json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != nil && err != io.EOF {
		return nil, fmt.Errorf("trailing content")
	}
	return value, nil
}

func canonicalValue(spec ParamSpec, value any) (any, bool) {
	switch spec.Type {
	case ParamString, ParamEnum:
		text, ok := value.(string)
		return text, ok
	case ParamInteger:
		number, ok := integerValue(value)
		if !ok {
			return nil, false
		}
		return int(number), true
	case ParamNumber:
		number, ok := asNumber(value)
		return number, ok
	case ParamBoolean:
		flag, ok := value.(bool)
		return flag, ok
	case ParamPoint:
		switch typed := value.(type) {
		case Point:
			return typed, true
		case map[string]any:
			x, xOK := asNumber(typed["x"])
			y, yOK := asNumber(typed["y"])
			if !xOK || !yOK {
				return nil, false
			}
			return Point{X: x, Y: y}, true
		default:
			return nil, false
		}
	case ParamBBox:
		switch typed := value.(type) {
		case BBox:
			return typed, true
		case map[string]any:
			x, xOK := asNumber(typed["x"])
			y, yOK := asNumber(typed["y"])
			w, wOK := asNumber(typed["w"])
			h, hOK := asNumber(typed["h"])
			if !xOK || !yOK || !wOK || !hOK {
				return nil, false
			}
			return BBox{X: x, Y: y, W: w, H: h}, true
		default:
			return nil, false
		}
	default:
		return nil, false
	}
}

// String returns a string parameter.
func (v Values) String(name string) (string, bool) {
	value, ok := v[name].(string)
	return value, ok
}

// Integer returns an integer parameter.
func (v Values) Integer(name string) (int, bool) {
	value, ok := v[name].(int)
	return value, ok
}

// Number returns a numeric parameter as float64.
func (v Values) Number(name string) (float64, bool) {
	switch value := v[name].(type) {
	case int:
		return float64(value), true
	case float64:
		return value, true
	default:
		return 0, false
	}
}

// Bool returns a boolean parameter.
func (v Values) Bool(name string) (bool, bool) {
	value, ok := v[name].(bool)
	return value, ok
}

// Point returns a point parameter.
func (v Values) Point(name string) (Point, bool) {
	value, ok := v[name].(Point)
	return value, ok
}

// BBox returns a box parameter.
func (v Values) BBox(name string) (BBox, bool) {
	value, ok := v[name].(BBox)
	return value, ok
}

// IsIntegral reports whether a float represents an integer.
func IsIntegral(value float64) bool { return value == math.Trunc(value) }
