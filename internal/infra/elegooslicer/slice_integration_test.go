package elegooslicer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// TestSliceIntegration runs the installed ElegooSlicer against the user's real
// presets. It only slices; nothing is sent to the printer.
//
//	ELEGOO_SLICER_TEST=1 go test ./internal/infra/elegooslicer -run Integration -v
//
// The model is a 20 × 20 × 10 mm block; ELEGOO_SLICER_TEST_MODEL overrides it.
func TestSliceIntegration(t *testing.T) {
	if os.Getenv("ELEGOO_SLICER_TEST") == "" {
		t.Skip("set ELEGOO_SLICER_TEST=1 to run the installed slicer")
	}
	if _, err := exec.LookPath(DefaultBinary); err != nil {
		t.Skip("elegoo-slicer not installed")
	}
	model := os.Getenv("ELEGOO_SLICER_TEST_MODEL")
	if model == "" {
		model = filepath.Join(t.TempDir(), "cube.stl")
		if err := os.WriteFile(model, []byte(cubeSTL(20, 20, 10)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(model); err != nil {
		t.Skipf("test model: %v", err)
	}

	s := New(Options{})
	fils, err := s.ListPresets(context.Background(), domain.KindFilament, "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range fils {
		names = append(names, f.Name)
	}
	for _, want := range []string{"Elegoo PLA+ @ECC2", "Elegoo Rapid PETG @ECC2"} {
		if !slices.Contains(names, want) {
			t.Errorf("ListPresets(filament) lacks %q", want)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := s.Slice(ctx, domain.SliceRequest{
		Models:    []string{model},
		Filaments: []string{"Elegoo PLA+ @ECC2"},
		OutputDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("result: time %v, %d layers, %.2f g, bed %s %v°C, warnings %q",
		res.EstimatedTime, res.Layers, res.TotalFilamentG, res.BedType, res.Plates[0].BedTempInitialLayer, res.Warnings)

	if res.Process != DefaultProcess || res.Printer != domain.DefaultPrinterPreset {
		t.Errorf("presets: %q %q", res.Printer, res.Process)
	}
	if res.Brim != domain.BrimNone || res.Plates[0].Settings["brim_type"] != "no_brim" {
		t.Errorf("brim %q / G-code brim_type %q, want no_brim", res.Brim, res.Plates[0].Settings["brim_type"])
	}
	if res.BedType != domain.BedTexturedPEIPlate || res.Plates[0].BedType != domain.BedTexturedPEIPlate {
		t.Errorf("bed type %q / G-code %q, want Textured PEI Plate", res.BedType, res.Plates[0].BedType)
	}
	if got := res.Plates[0].BedTempInitialLayer; !slices.Equal(got, []int{60}) {
		t.Errorf("first layer bed temperature %v, want [60]", got)
	}
	gcode, err := os.ReadFile(res.GCodePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gcode), ";TYPE:Brim") {
		t.Error("G-code has a brim section")
	}
	if !strings.Contains(string(gcode), "\nM190 S60") {
		t.Error("G-code does not wait for a 60 °C bed")
	}
	// Loose sanity bounds; the model may be edited.
	if d := time.Duration(res.EstimatedTime); d < time.Minute || d > 3*time.Hour {
		t.Errorf("estimated time %v out of range", d)
	}
	if res.TotalFilamentG <= 0 || res.Layers <= 0 {
		t.Errorf("filament %.2f g, %d layers", res.TotalFilamentG, res.Layers)
	}
	if fi, err := os.Stat(res.ThreeMFPath); err != nil || fi.Size() == 0 {
		t.Errorf(".gcode.3mf: %v", err)
	}

	// Two filaments, an override and a brim.
	res, err = s.Slice(ctx, domain.SliceRequest{
		Models:    []string{model},
		Filaments: []string{"Elegoo Rapid PETG @ECC2", "Elegoo PLA+ @ECC2"},
		Brim:      domain.BrimOuterOnly,
		Overrides: map[string]string{"wall_loops": "3", "enable_support": "1"},
		OutputDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	pl := res.Plates[0]
	if pl.Settings["wall_loops"] != "3" {
		t.Errorf("override not applied: wall_loops = %q", pl.Settings["wall_loops"])
	}
	if pl.Settings["brim_type"] != "outer_only" {
		t.Errorf("brim_type = %q, want outer_only", pl.Settings["brim_type"])
	}
	if gcode, err := os.ReadFile(pl.GCodePath); err != nil || !strings.Contains(string(gcode), ";TYPE:Brim") {
		t.Errorf("outer_only brim: no ;TYPE:Brim section (%v)", err)
	}
	if !strings.Contains(pl.Settings["filament_settings_id"], "Elegoo Rapid PETG @ECC2") {
		t.Errorf("filament_settings_id = %q", pl.Settings["filament_settings_id"])
	}
	// The .gcode.3mf records the changes so the GUI keeps them.
	_, files := readZip(t, res.ThreeMFPath)
	var proj struct {
		Different []string `json:"different_settings_to_system"`
	}
	if err := json.Unmarshal([]byte(files[projectSettingsEntry]), &proj); err != nil {
		t.Fatal(err)
	}
	if len(proj.Different) != 4 {
		t.Fatalf("different_settings_to_system = %q, want process, 2 filaments, printer", proj.Different)
	}
	for _, k := range []string{"brim_type", "enable_support", "wall_loops"} {
		if !slices.Contains(strings.Split(proj.Different[0], ";"), k) {
			t.Errorf("process entry %q lacks %s", proj.Different[0], k)
		}
	}
	if files["Metadata/plate_1.gcode"] != string(mustRead(t, pl.GCodePath)) {
		t.Error("embedded G-code differs from plate_1.gcode")
	}
	t.Logf("different_settings_to_system = %q", proj.Different)
	t.Logf("PETG: time %v, %v g, bed %v°C", res.EstimatedTime, res.FilamentUsedG, pl.BedTempInitialLayer)
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// cubeSTL returns an ASCII STL of an x × y × z block on the origin.
func cubeSTL(x, y, z float64) string {
	v := [8][3]float64{{0, 0, 0}, {x, 0, 0}, {x, y, 0}, {0, y, 0}, {0, 0, z}, {x, 0, z}, {x, y, z}, {0, y, z}}
	// Two outward-facing triangles per face.
	tris := [12][3]int{
		{0, 2, 1}, {0, 3, 2}, {4, 5, 6}, {4, 6, 7}, {0, 1, 5}, {0, 5, 4},
		{1, 2, 6}, {1, 6, 5}, {2, 3, 7}, {2, 7, 6}, {3, 0, 4}, {3, 4, 7},
	}
	var b strings.Builder
	b.WriteString("solid block\n")
	for _, tr := range tris {
		b.WriteString(" facet normal 0 0 0\n  outer loop\n")
		for _, i := range tr {
			fmt.Fprintf(&b, "   vertex %g %g %g\n", v[i][0], v[i][1], v[i][2])
		}
		b.WriteString("  endloop\n endfacet\n")
	}
	b.WriteString("endsolid block\n")
	return b.String()
}
