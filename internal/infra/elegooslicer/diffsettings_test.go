package elegooslicer

import (
	"archive/zip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const testConfig = "{\n\t\"brim_type\": \"no_brim\",\n\t\"different_settings_to_system\": [\n\t\t\"layer_height\",\n\t\t\"\",\n\t\t\"\"\n\t],\n" +
	"\t\"mystery_key\": \"1\",\n\t\"layer_height\": \"0.2\",\n\t\"sparse_infill_density\": \"15%\",\n\t\"wall_loops\": \"4\",\n" +
	"\t\"printable_height\": \"250\",\n\t\"nozzle_diameter\": [\n\t\t\"0.4\"\n\t],\n" +
	"\t\"textured_plate_temp\": [\n\t\t\"65\"\n\t],\n\t\"filament_type\": [\n\t\t\"PLA\"\n\t]\n}\n"

func writeTestZip(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, e := range [][2]string{
		{"[Content_Types].xml", "<types/>"},
		{projectSettingsEntry, testConfig},
		{"Metadata/plate_1.gcode", "G1 X1\n"},
		{"Metadata/plate_1.gcode.md5", "0123456789abcdef0123456789abcdef"},
	} {
		w, _ := zw.Create(e[0])
		_, _ = io.WriteString(w, e[1])
	}
	_ = zw.Close()
	_ = f.Close()
}

func readZip(t *testing.T, path string) (names []string, files map[string]string) {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = zr.Close() }()
	files = map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, f.Name)
		files[f.Name] = string(b)
	}
	return
}

func TestRecordDifferences(t *testing.T) {
	c := loadFixture(t)
	r := &resolved{
		printer:   mustGet(t, c, domain.KindMachine, "Acme X1 0.4 nozzle"),
		process:   mustGet(t, c, domain.KindProcess, "0.20mm Standard @X1"),
		filaments: []*Preset{mustGet(t, c, domain.KindFilament, "Acme PLA @X1")},
	}
	path := filepath.Join(t.TempDir(), "x.gcode.3mf")
	writeTestZip(t, path)
	warns, err := recordDifferences(path, c, r, []string{"brim_type", "mystery_key", "enable_support"})
	if err != nil {
		t.Fatal(err)
	}
	// mystery_key is in no preset; enable_support is not in the config.
	if len(warns) != 1 || !strings.Contains(warns[0], "mystery_key") {
		t.Errorf("warnings %q, want one for mystery_key", warns)
	}
	names, files := readZip(t, path)
	if !slices.Equal(names, []string{"[Content_Types].xml", projectSettingsEntry, "Metadata/plate_1.gcode", "Metadata/plate_1.gcode.md5"}) {
		t.Errorf("entries %q", names)
	}
	if files["Metadata/plate_1.gcode"] != "G1 X1\n" || files["Metadata/plate_1.gcode.md5"] != "0123456789abcdef0123456789abcdef" {
		t.Error("G-code or md5 changed")
	}
	var cfg struct {
		Different []string `json:"different_settings_to_system"`
	}
	if err := json.Unmarshal([]byte(files[projectSettingsEntry]), &cfg); err != nil {
		t.Fatal(err)
	}
	// brim_type is a tool key (process); wall_loops 4 != 3 (process); layer_height kept from the CLI's own
	// entry; printable_height 250 != 256 (printer); the filament's 65 != 60.
	want := []string{"brim_type;layer_height;wall_loops", "textured_plate_temp", "printable_height"}
	if !slices.Equal(cfg.Different, want) {
		t.Errorf("different_settings_to_system = %q, want %q", cfg.Different, want)
	}
	// Everything outside the array is byte-identical.
	stripped := func(s string) string {
		i := strings.Index(s, "\"different_settings_to_system\"")
		j := strings.Index(s[i:], "],") + i
		return s[:i] + s[j:]
	}
	if stripped(files[projectSettingsEntry]) != stripped(testConfig) {
		t.Error("project_settings.config changed outside different_settings_to_system")
	}
}

func TestRecordDifferencesForcedAbsentKey(t *testing.T) {
	c := loadFixture(t)
	r := &resolved{
		printer:   mustGet(t, c, domain.KindMachine, "Acme X1 0.4 nozzle"),
		process:   mustGet(t, c, domain.KindProcess, "0.12mm Fine @X1"),
		filaments: []*Preset{mustGet(t, c, domain.KindFilament, "Acme PLA @X1")},
	}
	// layer_height is set by the process preset, filament_type by a filament
	// preset (via the library), nozzle_diameter by the machine: forced keys
	// land in the section that knows them even when equal to the preset.
	cfg := map[string]json.RawMessage{
		"sparse_infill_density": json.RawMessage(`"20%"`), "filament_type": json.RawMessage(`["PETG"]`),
	}
	got, warns := differentSettings(c, cfg, r, []string{"sparse_infill_density", "filament_type"})
	if len(warns) != 0 {
		t.Errorf("warnings %q", warns)
	}
	if !slices.Equal(got, []string{"sparse_infill_density", "filament_type", ""}) {
		t.Errorf("got %q", got)
	}
}

// User presets are recorded against their system parent (inherits_group),
// the way the GUI writes them: the GUI rebuilds a user preset from its system
// parent plus the listed keys, so the user preset's own values must be listed
// too, not only the request's changes.
func TestDifferentSettingsUserPresets(t *testing.T) {
	c := loadFixture(t)
	r := &resolved{
		printer:   mustGet(t, c, domain.KindMachine, "Acme X1 0.4 nozzle"),
		process:   mustGet(t, c, domain.KindProcess, "My Standard"), // 40% over the system 15%
		filaments: []*Preset{mustGet(t, c, domain.KindFilament, "My PETG"), mustGet(t, c, domain.KindFilament, "Acme PETG @X1")},
	}
	cfg := map[string]json.RawMessage{
		"brim_type":                 json.RawMessage(`"no_brim"`),
		"sparse_infill_density":     json.RawMessage(`"40%"`), // the user preset's value
		"wall_loops":                json.RawMessage(`"3"`),   // the system value
		"layer_height":              json.RawMessage(`"0.2"`),
		"textured_plate_temp":       json.RawMessage(`["75","70"]`), // user filament's, system's
		"filament_type":             json.RawMessage(`["PETG","PETG"]`),
		"filament_extruder_variant": json.RawMessage(`["Direct Drive Standard","Direct Drive Standard"]`),
		"printable_height":          json.RawMessage(`"256"`),
	}
	got, warns := differentSettings(c, cfg, r, []string{"brim_type"})
	if len(warns) != 0 {
		t.Errorf("warnings %q", warns)
	}
	// filament_extruder_variant: set by the user filament, not by its system
	// parent (built-in default), so it is recorded for that filament only.
	want := []string{"brim_type;sparse_infill_density", "filament_extruder_variant;textured_plate_temp", "", ""}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	// A user preset's value changed back to its system parent's is not a
	// difference: the GUI's rebuild from the parent gives the same value.
	cfg["sparse_infill_density"] = json.RawMessage(`"15%"`)
	got, _ = differentSettings(c, cfg, r, nil)
	if got[0] != "" {
		t.Errorf("process entry %q, want empty", got[0])
	}
}

func TestSystemBase(t *testing.T) {
	c := loadFixture(t)
	for _, tc := range []struct {
		kind       domain.PresetKind
		name, base string
	}{
		{domain.KindProcess, "My Standard", "0.20mm Standard @X1"},
		{domain.KindProcess, "0.12mm Fine @X1", "0.12mm Fine @X1"},
		{domain.KindFilament, "My PETG", "Acme PETG @X1"},
		{domain.KindFilament, "My PLA", "My PLA"}, // a user base, no system ancestor
		{domain.KindMachine, "My X1", "Acme X1 0.4 nozzle"},
	} {
		if got := c.systemBase(mustGet(t, c, tc.kind, tc.name)).Name; got != tc.base {
			t.Errorf("systemBase(%q) = %q, want %q", tc.name, got, tc.base)
		}
	}
}
