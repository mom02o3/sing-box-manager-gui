package main

import (
	"strings"
	"testing"
)

func TestRunPanelRejectsInvalidStartup(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{"no parent handshake", ""},
		{"missing session", `{"URL":"http://127.0.0.1:9090"}`},
		{"external URL", `{"URL":"http://example.invalid:9090","Token":"test"}`},
		{"unsupported protocol", `{"URL":"https://127.0.0.1:9090","Token":"test"}`},
		{"unsupported route", `{"URL":"http://127.0.0.1:9090","Token":"test","Route":"/api/settings"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := runPanel(strings.NewReader(tc.message)); err == nil {
				t.Fatal("invalid startup parameters must not open a WebView")
			}
		})
	}
}
