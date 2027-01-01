package domain

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Kind is a preset type. The values match the "type" key of ElegooSlicer's
// preset JSON files and the directory names under system/<vendor>/.
type PresetKind string

const (
	KindMachine  PresetKind = "machine"
	KindProcess  PresetKind = "process"
	KindFilament PresetKind = "filament"
)

// ParseKind accepts the preset kinds plus the GUI's names for them
// ("printer", "print").
func ParseKind(s string) (PresetKind, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "machine", "printer":
		return KindMachine, nil
	case "process", "print":
		return KindProcess, nil
	case "filament":
		return KindFilament, nil
	}
	return "", fmt.Errorf("unknown preset kind %q (want machine, process or filament)", s)
}

// PresetInfo is a preset as listed by ListPresets.
type PresetInfo struct {
	Name     string     `json:"name"`
	Kind     PresetKind `json:"kind"`
	Vendor   string     `json:"vendor,omitempty"`
	System   bool       `json:"system"`
	Inherits string     `json:"inherits,omitempty"`

	PrinterModel   string `json:"printer_model,omitempty"`   // machine
	NozzleDiameter string `json:"nozzle_diameter,omitempty"` // machine
	LayerHeight    string `json:"layer_height,omitempty"`    // process
	FilamentType   string `json:"filament_type,omitempty"`   // filament
	FilamentVendor string `json:"filament_vendor,omitempty"` // filament

	// Condition is set when compatibility depends on a
	// compatible_printers_condition expression, which this package does not
	// evaluate (the slicer's PlaceholderParser does). Such presets are listed,
	// matching the GUI's "compatible on error" fallback.
	Condition string `json:"compatible_printers_condition,omitempty"`
}

// Request describes one slicing job.
type SliceRequest struct {
	// Models are STL, STEP, OBJ or 3MF files. A 3MF must come first.
	Models []string
	// Printer is a machine preset. Default DefaultPrinter.
	Printer string
	// Process is a process preset. Default: the printer's
	// default_print_profile, else DefaultProcess.
	Process string
	// Filaments are filament presets, one per tool (filament 1, 2, ...).
	// Default: the printer's first default_filament_profile.
	Filaments []string
	// FilamentIDs optionally assigns a filament (1-based) to each object, in
	// load order (--load-filament-ids). Default: everything uses filament 1.
	FilamentIDs []int
	// BedType selects the plate. Default: the printer's default_bed_type
	// (Textured PEI Plate for the CC2).
	BedType BedType
	// Brim is the brim_type setting. Default BrimNone ("no_brim"), the
	// project rule; the slicer's own default is "auto_brim" and no CC2 profile
	// sets it. Use BrimOuterOnly etc. for parts with a small footprint.
	Brim BrimType
	// Overrides are extra settings, key → value in the slicer's own
	// serialization (as printed in the G-code CONFIG_BLOCK, e.g.
	// "sparse_infill_density": "20%", "wall_loops": "3"). Per-filament keys
	// take one comma-separated value per filament. They are passed on the
	// command line, which the CLI applies over all loaded presets.
	Overrides map[string]string
	// OutputDir receives the G-code, the .gcode.3mf, result.json and
	// slicer.log. Default: a new temporary directory.
	OutputDir string
	// Name is the base name of the exported .gcode.3mf. Default: the first
	// model's file name without extension.
	Name string
	// Arrange and Orient map to --arrange/--orient. Nil leaves the CLI's
	// default: arrange loose models, keep a 3MF's layout; don't orient.
	Arrange *bool
	Orient  *bool
	// SkipThreeMF skips exporting the .gcode.3mf.
	SkipThreeMF bool
}

// Result is a finished slice.
type SliceResult struct {
	OutputDir string `json:"output_dir"`
	// GCodePath is plate 1's G-code. ThreeMFPath is the .gcode.3mf holding
	// the model, settings and G-code of every plate, as the GUI sends it.
	GCodePath   string       `json:"gcode_path"`
	ThreeMFPath string       `json:"gcode_3mf_path,omitempty"`
	LogPath     string       `json:"log_path"`
	Plates      []SlicePlate `json:"plates"`

	// Totals over all plates.
	EstimatedTime  Duration  `json:"estimated_time"`
	Layers         int       `json:"layers"`
	FilamentUsedG  []float64 `json:"filament_used_g"`
	TotalFilamentG float64   `json:"total_filament_g"`

	Printer   string            `json:"printer"`
	Process   string            `json:"process"`
	Filaments []string          `json:"filaments"`
	BedType   BedType           `json:"bed_type"`
	Brim      BrimType          `json:"brim_type"`
	Overrides map[string]string `json:"overrides,omitempty"`
	Warnings  []string          `json:"warnings,omitempty"`
}

// DefaultPrinter is the machine preset used when none is given.
const DefaultPrinterPreset = "Elegoo Centauri Carbon 2 0.4 nozzle"

// Plate is one sliced plate.
type SlicePlate struct {
	Index         int      `json:"index"`
	GCodePath     string   `json:"gcode_path"`
	EstimatedTime Duration `json:"estimated_time"`
	// FirstLayerTime is the estimated time of the first layer.
	FirstLayerTime Duration `json:"first_layer_time"`
	Layers         int      `json:"layers"`
	MaxZ           float64  `json:"max_z_mm,omitempty"`
	// Per filament (tool), in tool order.
	FilamentUsedMM  []float64 `json:"filament_used_mm,omitempty"`
	FilamentUsedCM3 []float64 `json:"filament_used_cm3,omitempty"`
	FilamentUsedG   []float64 `json:"filament_used_g,omitempty"`
	TotalFilamentG  float64   `json:"total_filament_g"`
	FilamentCost    float64   `json:"filament_cost,omitempty"`
	BedType         BedType   `json:"bed_type,omitempty"`
	// Bed temperatures (°C) per filament for this plate type.
	BedTemp             []int  `json:"bed_temp,omitempty"`
	BedTempInitialLayer []int  `json:"bed_temp_initial_layer,omitempty"`
	HasThumbnail        bool   `json:"has_thumbnail"`
	Warning             string `json:"warning,omitempty"`
	// Settings is the G-code's CONFIG_BLOCK: every setting as the slicer
	// serialized it. Left out of JSON because it is large.
	Settings map[string]string `json:"-"`
}

// Duration is a time.Duration that marshals to JSON as a string like "29m54s".
type Duration time.Duration

func (d Duration) String() string { return time.Duration(d).String() }

func (d Duration) MarshalJSON() ([]byte, error) { return []byte(strconv.Quote(d.String())), nil }

func (d *Duration) UnmarshalJSON(b []byte) error {
	s, err := strconv.Unquote(string(b))
	if err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

// Slicer slices models into G-code.
type Slicer interface {
	Slice(ctx context.Context, req SliceRequest) (*SliceResult, error)
}

// PresetLister lists the slicer's presets of a kind that are compatible
// with a printer preset.
type PresetLister interface {
	ListPresets(ctx context.Context, kind PresetKind, printer string) ([]PresetInfo, error)
}

// SlicerOpener opens a file in the slicer's GUI.
type SlicerOpener interface {
	// Open starts the GUI on path, detached, and returns its process ID.
	Open(ctx context.Context, path string) (int, error)
}
