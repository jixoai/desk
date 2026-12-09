package engine

import "testing"

// The engine rejects any /stream target whose flags are not strictly ascending, so the
// exact order of this string is part of the protocol, not a formatting preference.
func TestStreamQueryKeepsEngineFlagOrder(t *testing.T) {
	cases := []struct {
		name string
		opts Options
		want string
	}{
		{"spectator", Options{View: true, Codec: "hevc"}, "view=1&codec=hevc"},
		{"owner without codec", Options{TakeInput: true, Clipboard: true}, "take=1&clipboard=1"},
		{"owner with codec", Options{TakeInput: true, Clipboard: true, Codec: "h264"}, "take=1&clipboard=1&codec=h264"},
		{"spectator without clipboard", Options{View: true}, "view=1"},
		{"nothing", Options{}, ""},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := streamQuery(test.opts); got != test.want {
				t.Errorf("streamQuery(%s) = %q, want %q", test.name, got, test.want)
			}
		})
	}
}

// A query the engine will parse must never repeat or descend; this catches a future edit
// that reintroduces alphabetical sorting.
func TestStreamQueryNeverDescends(t *testing.T) {
	order := map[string]int{"view=1": 0, "take=1": 1, "clipboard=1": 2}
	for _, opts := range []Options{
		{View: true, Codec: "hevc"},
		{TakeInput: true, Clipboard: true, Codec: "h264"},
		{TakeInput: true, Clipboard: true},
	} {
		query := streamQuery(opts)
		last := -1
		for _, flag := range splitFlags(query) {
			index, ok := order[flag]
			if !ok {
				index = 5
			}
			if index <= last {
				t.Fatalf("query %q has flags out of order at %q", query, flag)
			}
			last = index
		}
	}
}

func splitFlags(query string) []string {
	if query == "" {
		return nil
	}
	var flags []string
	start := 0
	for i := 0; i <= len(query); i++ {
		if i == len(query) || query[i] == '&' {
			flags = append(flags, query[start:i])
			start = i + 1
		}
	}
	return flags
}
