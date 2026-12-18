// Package jcs implements the subset of RFC 8785 JSON Canonicalization Scheme
// needed by the CU idempotency contract: object keys sorted by UTF-16 code
// units, no insignificant whitespace, ECMAScript number formatting.
package jcs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Canonicalize returns the RFC 8785 encoding of value. value must be a tree of
// nil, bool, string, json.Number, float64, []any and map[string]any.
func Canonicalize(value any) ([]byte, error) {
	var buffer bytes.Buffer
	if err := appendValue(&buffer, value); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// CanonicalizeJSON canonicalizes a JSON document.
func CanonicalizeJSON(raw []byte) ([]byte, error) {
	value, err := Decode(raw)
	if err != nil {
		return nil, err
	}
	return Canonicalize(value)
}

// Decode parses JSON while preserving number spelling through json.Number.
func Decode(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	// Reject trailing non-whitespace tokens.
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return nil, fmt.Errorf("jcs: trailing JSON value")
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("jcs: trailing content: %w", err)
	}
	return value, nil
}

func appendValue(buffer *bytes.Buffer, value any) error {
	switch typed := value.(type) {
	case nil:
		buffer.WriteString("null")
	case bool:
		if typed {
			buffer.WriteString("true")
		} else {
			buffer.WriteString("false")
		}
	case string:
		appendString(buffer, typed)
	case json.Number:
		formatted, err := formatNumber(string(typed))
		if err != nil {
			return err
		}
		buffer.WriteString(formatted)
	case float64:
		formatted, err := formatNumber(strconv.FormatFloat(typed, 'g', -1, 64))
		if err != nil {
			return err
		}
		buffer.WriteString(formatted)
	case int:
		buffer.WriteString(strconv.FormatInt(int64(typed), 10))
	case int64:
		buffer.WriteString(strconv.FormatInt(typed, 10))
	case int32:
		buffer.WriteString(strconv.FormatInt(int64(typed), 10))
	case float32:
		formatted, err := formatNumber(strconv.FormatFloat(float64(typed), 'g', -1, 32))
		if err != nil {
			return err
		}
		buffer.WriteString(formatted)
	case []any:
		buffer.WriteByte('[')
		for index, item := range typed {
			if index > 0 {
				buffer.WriteByte(',')
			}
			if err := appendValue(buffer, item); err != nil {
				return err
			}
		}
		buffer.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool { return utf16Less(keys[i], keys[j]) })
		buffer.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				buffer.WriteByte(',')
			}
			appendString(buffer, key)
			buffer.WriteByte(':')
			if err := appendValue(buffer, typed[key]); err != nil {
				return err
			}
		}
		buffer.WriteByte('}')
	default:
		return fmt.Errorf("jcs: unsupported value type %T", value)
	}
	return nil
}

func appendString(buffer *bytes.Buffer, value string) {
	buffer.WriteByte('"')
	for _, r := range value {
		switch r {
		case '"':
			buffer.WriteString(`\"`)
		case '\\':
			buffer.WriteString(`\\`)
		case '\b':
			buffer.WriteString(`\b`)
		case '\f':
			buffer.WriteString(`\f`)
		case '\n':
			buffer.WriteString(`\n`)
		case '\r':
			buffer.WriteString(`\r`)
		case '\t':
			buffer.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(buffer, `\u%04x`, r)
			} else {
				buffer.WriteRune(r)
			}
		}
	}
	buffer.WriteByte('"')
}

func utf16Less(left, right string) bool {
	a := utf16.Encode([]rune(left))
	b := utf16.Encode([]rune(right))
	for index := 0; index < len(a) && index < len(b); index++ {
		if a[index] != b[index] {
			return a[index] < b[index]
		}
	}
	return len(a) < len(b)
}

// maxSafeInteger is the largest integer that IEEE-754 binary64 represents
// exactly. Integers beyond it MUST be rounded through float64 (RFC 8785 §3.2.2.3).
const maxSafeInteger = int64(1) << 53

// formatNumber converts a JSON number to its ECMAScript/JSON canonical form.
func formatNumber(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if number, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		if number >= -maxSafeInteger && number <= maxSafeInteger {
			return strconv.FormatInt(number, 10), nil
		}
	}
	value, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return "", fmt.Errorf("jcs: invalid number %q: %w", raw, err)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "", fmt.Errorf("jcs: non-finite number %q", raw)
	}
	if value == 0 {
		return "0", nil
	}
	abs := math.Abs(value)
	if abs >= 1e-6 && abs < 1e21 {
		return strconv.FormatFloat(value, 'f', -1, 64), nil
	}
	// Go uses e+06/e-07; ECMAScript trims the exponent sign's zero padding and
	// keeps the explicit plus sign.
	formatted := strconv.FormatFloat(value, 'e', -1, 64)
	mantissa, exponent, found := strings.Cut(formatted, "e")
	if !found {
		return formatted, nil
	}
	sign := "+"
	if strings.HasPrefix(exponent, "-") {
		sign = "-"
		exponent = exponent[1:]
	} else if strings.HasPrefix(exponent, "+") {
		exponent = exponent[1:]
	}
	exponent = strings.TrimLeft(exponent, "0")
	if exponent == "" {
		exponent = "0"
	}
	return mantissa + "e" + sign + exponent, nil
}
