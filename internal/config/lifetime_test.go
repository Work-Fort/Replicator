package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLifetimeSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string
		env  map[string]string
		step int
		err  string
	}{
		{name: "defaults", step: DefaultLifetimeMilestoneStep},
		{name: "config file", file: "lifetime:\n  milestone:\n    step: 100\n", step: 100},
		{name: "environment", env: map[string]string{"REPLICATOR_LIFETIME_MILESTONE_STEP": "25"}, step: 25},
		{name: "off", env: map[string]string{"REPLICATOR_LIFETIME_MILESTONE_STEP": "0"}, step: 0},
		{name: "not a number", env: map[string]string{"REPLICATOR_LIFETIME_MILESTONE_STEP": "fifty"}, err: KeyLifetimeMilestoneStep},
		{name: "negative", env: map[string]string{"REPLICATOR_LIFETIME_MILESTONE_STEP": "-50"}, err: KeyLifetimeMilestoneStep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			if tc.file != "" {
				dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "replicator")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			mustLoad(t)
			got, err := Lifetime()
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("err %v, want one naming %s", err, tc.err)
				}
				return
			}
			if err != nil || got.MilestoneStepH != tc.step {
				t.Errorf("got %+v, %v; want step %d", got, err, tc.step)
			}
		})
	}
}
