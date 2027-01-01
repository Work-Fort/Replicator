package domain

import (
	"strings"
	"testing"
)

func TestSafeDisplayName(t *testing.T) {
	const sub = "0b6d1f9e-7a43-4b53-9f0c-1c2d3e4f5a6b"
	for name, want := range map[string]string{
		"Kim":                           "Kim",
		"  Kim \n Lee ":                 "Kim Lee",
		"Zoë O'Brien-Łuk":               "Zoë O'Brien-Łuk",
		"山田 太郎":                         "山田 太郎",
		"kim42":                         "kim42",
		"":                              "",
		"kim@example.com":               "",
		"Kim <kim@example.com>":         "",
		sub:                             "",
		strings.ToUpper(sub):            "",
		"user " + sub:                   "",
		"usr_kim":                       "",
		"9f8e7d6c5b4a39281706f5e4d3c2b": "",
		"eyJhbGciOi.eyJzdWIi.c2ln":      "",
		"https://example.com":           "",
		"5551234567":                    "",
		"Kim\u202egnp":                  "",
		"Kim\x00":                       "",
		"Kim\xff":                       "",
		strings.Repeat("k", 81):         "",
	} {
		if got := SafeDisplayName(name, sub); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
	if got := SafeDisplayName("Kim", "kim"); got != "" {
		t.Errorf("the subject is shown: %q", got)
	}
}
