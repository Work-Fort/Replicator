package config

import (
	"encoding/base64"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealingKey(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(0xff - i) // its base64 has characters of either alphabet
	}
	for name, text := range map[string]string{
		"base64": base64.StdEncoding.EncodeToString(raw), "base64 without padding": base64.RawStdEncoding.EncodeToString(raw),
		"base64url": base64.URLEncoding.EncodeToString(raw), "hex": hex.EncodeToString(raw), "upper-case hex": strings.ToUpper(hex.EncodeToString(raw)),
	} {
		isolate(t)
		t.Setenv("REPLICATOR_CREDENTIALS_SEALING_KEY", text)
		mustLoad(t)
		if got, err := SealingKey(); err != nil || got.Reveal() != string(raw) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, text := range []string{"too-short", base64.StdEncoding.EncodeToString(raw[:31]), hex.EncodeToString(raw) + "00", strings.Repeat("!", 44)} {
		isolate(t)
		t.Setenv("REPLICATOR_CREDENTIALS_SEALING_KEY", text)
		mustLoad(t)
		if got, err := SealingKey(); err == nil || got.Set() || !strings.Contains(err.Error(), KeySealingKey) || strings.Contains(err.Error(), text) {
			t.Errorf("%q: %v, want an error that names the key and does not repeat its value", text, err)
		}
	}
}

func TestSealingKeyFile(t *testing.T) {
	isolate(t)
	t.Setenv("REPLICATOR_CREDENTIALS_SEALING_KEY", "")
	mustLoad(t)
	if got, err := SealingKey(); err != nil || got.Set() {
		t.Errorf("without one: %v, %v", got.Set(), err)
	}
	dir := isolate(t)
	content := "credentials:\n  sealing_key: \"" + strings.Repeat("ab", 32) + "\"\n"
	writeFile(t, filepath.Join(dir, "config.yaml"), content, 0o644)
	if err := Load(); err == nil {
		t.Error("a config file with the key that others can read is taken")
	}
	dir = isolate(t)
	writeFile(t, filepath.Join(dir, "secrets.yaml"), content, 0o600)
	mustLoad(t)
	if got, err := SealingKey(); err != nil || got.Reveal() != strings.Repeat("\xab", 32) {
		t.Errorf("from the secrets file: %v", err)
	}
}
