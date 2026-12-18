package jcs

import (
	"encoding/json"
	"testing"
)

func decode(t *testing.T, raw string) any {
	t.Helper()
	value, err := Decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestCanonicalizeSortsKeysAndDropsWhitespace(t *testing.T) {
	value := decode(t, `{ "b": 1, "a": "x" }`)
	canonical, err := Canonicalize(value)
	if err != nil {
		t.Fatal(err)
	}
	if string(canonical) != `{"a":"x","b":1}` {
		t.Fatalf("canonical = %s", canonical)
	}
}

func TestCanonicalizeNestedAndNumbers(t *testing.T) {
	value := decode(t, `{"z":[3,1.50,true,null],"a":{"y":"\u20ac","x":4.5}}`)
	canonical, err := Canonicalize(value)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"a":{"x":4.5,"y":"€"},"z":[3,1.5,true,null]}`
	if string(canonical) != want {
		t.Fatalf("canonical = %s, want %s", canonical, want)
	}
}

func TestCanonicalizeEscapesControlCharactersOnly(t *testing.T) {
	value := map[string]any{"s": "line\nquote\"slash\\tab\t"}
	canonical, err := Canonicalize(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(canonical, &decoded); err != nil {
		t.Fatalf("canonical output is not valid JSON: %v", err)
	}
	if decoded["s"] != "line\nquote\"slash\\tab\t" {
		t.Fatalf("round-trip mismatch: %q", decoded["s"])
	}
}

func TestCanonicalizeUTF16KeyOrder(t *testing.T) {
	// U+1F600 is the surrogate pair D83D DE00; its first code unit sorts before
	// U+FFFF, which is the whole point of RFC 8785 UTF-16 ordering.
	value := map[string]any{"\U0001F600": 1, "\uFFFF": 2}
	canonical, err := Canonicalize(value)
	if err != nil {
		t.Fatal(err)
	}
	if string(canonical) != "{\"\U0001F600\":1,\"\uFFFF\":2}" {
		t.Fatalf("canonical = %s", canonical)
	}
}

func TestDecodeRejectsTrailingContent(t *testing.T) {
	if _, err := Decode([]byte(`{} {}`)); err == nil {
		t.Fatal("expected trailing content to be rejected")
	}
}

func canonicalNumber(t *testing.T, raw string) string {
	t.Helper()
	canonical, err := CanonicalizeJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return string(canonical)
}

func TestNumberFormattingMatchesRFC8785(t *testing.T) {
	cases := map[string]string{
		"1e30":                 "1e+30",
		"1e+30":                "1e+30",
		"1e21":                 "1e+21",
		"1e20":                 "100000000000000000000",
		"1e-7":                 "1e-7",
		"0.000001":             "0.000001",
		"9007199254740991":     "9007199254740991",
		"9007199254740992":     "9007199254740992",
		"9007199254740993":     "9007199254740992",
		"18446744073709551616": "18446744073709552000",
	}
	for raw, want := range cases {
		if got := canonicalNumber(t, raw); got != want {
			t.Fatalf("canonical(%s) = %s, want %s", raw, got, want)
		}
	}
}
