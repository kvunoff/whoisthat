package TCPServer

import (
	"encoding/json"
	"testing"
)

func TestDecodeRestoreDBData(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
		day  string
		ok   bool
	}{
		{name: "missing data", raw: nil, ok: true},
		{name: "null data", raw: json.RawMessage("null"), ok: true},
		{name: "empty object", raw: json.RawMessage(`{}`), ok: true},
		{name: "selected day", raw: json.RawMessage(`{"day":"20260101"}`), day: "20260101", ok: true},
		{name: "invalid json", raw: json.RawMessage(`{"day":`), ok: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := decodeRestoreDBData(tc.raw)
			if tc.ok && err != nil {
				t.Fatalf("decodeRestoreDBData: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("expected a decode error")
			}
			if data.Day != tc.day {
				t.Fatalf("day = %q, want %q", data.Day, tc.day)
			}
		})
	}
}
