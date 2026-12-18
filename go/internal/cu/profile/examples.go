package profile

import "encoding/json"

// Example is a built-in draft returned by GET /profiles/examples.
type Example struct {
	ID      string          `json:"id"`
	Profile json.RawMessage `json:"profile"`
}

// Examples returns the four built-in drafts from the shared CU contract. They
// are drafts only: nothing is written to the registry.
func Examples() []Example {
	return []Example{
		{ID: "wechat", Profile: json.RawMessage(`{"id":"wechat","match":{"exe":"WeChat.exe"},"observe":["pixel"],"act":["desk_input","desk_macro"]}`)},
		{ID: "browser", Profile: json.RawMessage(`{"id":"browser","match":{"exe":["chrome.exe","msedge.exe"]},"observe":["cdp"],"act":["desk_input","desk_macro"]}`)},
		{ID: "notepad-uia", Profile: json.RawMessage(`{"id":"notepad-uia","match":{"exe":"notepad.exe"},"observe":["uia"],"act":["uia_pattern","desk_input"]}`)},
		{ID: "canvas-no-ax", Profile: json.RawMessage(`{"id":"canvas-no-ax","match":{"exe":"CanvasApp.exe"},"observe":["pixel"],"act":["desk_input","desk_macro"]}`)},
	}
}
