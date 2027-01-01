// Package elegooslicer is the ElegooSlicer adapter. It slices models for the
// Elegoo Centauri Carbon 2 with the installed ElegooSlicer command line:
// it resolves presets the way ElegooSlicer's PresetBundle does and drives
// the CLI (src/ElegooSlicer.cpp) with the result. It also opens files in the
// GUI and reads the printer list the GUI keeps. See README.md.
//
// Slicer implements domain.Slicer, domain.PresetLister and
// domain.SlicerOpener; PrinterList implements domain.PrinterDirectory.
package elegooslicer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The ports the adapters implement.
var (
	_ domain.Slicer           = (*Slicer)(nil)
	_ domain.PresetLister     = (*Slicer)(nil)
	_ domain.SlicerOpener     = (*Slicer)(nil)
	_ domain.SlicerProbe      = (*Slicer)(nil)
	_ domain.PrinterDirectory = (*PrinterList)(nil)
)

// Defaults for the CC2.
const (
	DefaultProcess = "0.20mm Standard @Elegoo CC2 0.4 nozzle"
	DefaultBinary  = "elegoo-slicer"
)

// Options configures a Slicer.
type Options struct {
	// Binary is the ElegooSlicer executable. Default "elegoo-slicer" on PATH.
	Binary  string
	Catalog CatalogOptions
	// LogDir is where the window's output goes when Open starts the GUI
	// (elegoo-slicer.log). Empty: it is discarded.
	LogDir string
}

// Slicer runs ElegooSlicer. It is safe for concurrent use.
type Slicer struct {
	binary  string
	catOpts CatalogOptions
	logDir  string

	mu  sync.Mutex
	cat *Catalog
	// userPrint is the user presets' fingerprint when cat was loaded.
	userPrint string
}

// New returns a Slicer. Presets are loaded on first use.
func New(opts Options) *Slicer {
	if opts.Binary == "" {
		opts.Binary = DefaultBinary
	}
	return &Slicer{binary: opts.Binary, catOpts: opts.Catalog, logDir: opts.LogDir}
}

// Catalog returns the preset catalog. It loads it on first use and loads it
// again when the user presets changed since (a file added, removed or saved:
// see userFingerprint). System presets are read once.
func (s *Slicer) Catalog() (*Catalog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fp := userFingerprint(s.catOpts)
	if s.cat == nil || fp != s.userPrint {
		cat, err := LoadCatalog(s.catOpts)
		if err != nil {
			return nil, err
		}
		s.cat, s.userPrint = cat, fp
	}
	return s.cat, nil
}

// Reload re-reads all presets, system ones included (after the GUI updated
// its bundles).
func (s *Slicer) Reload() error {
	fp := userFingerprint(s.catOpts)
	cat, err := LoadCatalog(s.catOpts)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cat, s.userPrint = cat, fp
	s.mu.Unlock()
	return nil
}

// ListPresets lists the presets of a kind compatible with a printer preset
// (default DefaultPrinter), using the slicer's compatibility rules.
func (s *Slicer) ListPresets(ctx context.Context, kind domain.PresetKind, printer string) ([]domain.PresetInfo, error) {
	if err := s.Available(ctx); err != nil {
		return nil, err
	}
	cat, err := s.Catalog()
	if err != nil {
		return nil, err
	}
	if printer == "" {
		printer = domain.DefaultPrinterPreset
	}
	return cat.List(kind, printer)
}

// Available reports whether ElegooSlicer can be run on this host. It fails
// with a domain.ErrUnavailable error when the executable is not found: the
// daemon also runs on hosts that have no slicer.
func (s *Slicer) Available(context.Context) error {
	if _, err := exec.LookPath(s.binary); err != nil {
		return &domain.Error{Kind: domain.ErrUnavailable, Cause: err,
			Msg: "ElegooSlicer is not installed on this machine (no elegoo-slicer on PATH; set slicer or ELEGOO_SLICER), so slicing, presets and the slicer window are not available"}
	}
	return nil
}

// Public is the slicer's own account of the failure (domain.PublicError).
func (e *SliceError) Public() string { return e.Error() }

// Is makes a slicer failure a domain.ErrRejected.
func (e *SliceError) Is(target error) bool { return target == domain.ErrRejected }

// SliceError is a failure reported by the slicer (result.json).
type SliceError struct {
	Code    int      // CLI_* return code (libslic3r/Utils.hpp)
	Message string   // error_string
	Log     []string // tail of the slicer log
}

func (e *SliceError) Error() string {
	msg := fmt.Sprintf("slicer failed (code %d): %s", e.Code, e.Message)
	if hint := codeHints[e.Code]; hint != "" {
		msg += " (" + hint + ")"
	}
	if len(e.Log) > 0 {
		msg += "\n" + strings.Join(e.Log, "\n")
	}
	return msg
}

var codeHints = map[int]string{
	-5:  "a preset file could not be loaded",
	-13: "the .gcode.3mf could not be written",
	-17: "the process preset does not list the printer in compatible_printers",
	-61: "a filament has no bed temperature (0) for the selected plate",
}

type resultFile struct {
	ReturnCode   int    `json:"return_code"`
	ErrorString  string `json:"error_string"`
	SlicedPlates []struct {
		ID             int    `json:"id"`
		WarningMessage string `json:"warning_message"`
	} `json:"sliced_plates"`
}

var overrideKey = regexp.MustCompile(`^[a-z0-9_]+$`)

// resolved holds the presets of a request.
type resolved struct {
	printer, process *Preset
	filaments        []*Preset
	bedType          domain.BedType
	brim             domain.BrimType
	warnings         []string
}

func (s *Slicer) resolve(req *domain.SliceRequest) (*resolved, error) {
	cat, err := s.Catalog()
	if err != nil {
		return nil, err
	}
	r := &resolved{}
	if req.Printer == "" {
		req.Printer = domain.DefaultPrinterPreset
	}
	if r.printer, err = cat.Get(domain.KindMachine, req.Printer); err != nil {
		return nil, err
	}
	if req.Process == "" {
		req.Process = r.printer.String("default_print_profile")
		if req.Process == "" {
			req.Process = DefaultProcess
		}
	}
	if r.process, err = cat.Get(domain.KindProcess, req.Process); err != nil {
		return nil, err
	}
	// The CLI's check (ElegooSlicer.cpp, "upwards check"): the process's
	// compatible_printers must contain the machine's system name.
	if !slices.Contains(r.process.Strings("compatible_printers"), r.printer.SystemName) {
		return nil, domain.Invalidf("process %q is not compatible with printer %q (its compatible_printers does not list %q)",
			r.process.Name, r.printer.Name, r.printer.SystemName)
	}
	if len(req.Filaments) == 0 {
		if def := r.printer.Strings("default_filament_profile"); len(def) > 0 {
			req.Filaments = def[:1]
		} else {
			return nil, domain.Invalidf("no filament given and the printer has no default_filament_profile")
		}
	}
	for i, name := range req.Filaments {
		f, err := cat.Get(domain.KindFilament, name)
		if err != nil {
			return nil, err
		}
		if !cat.CompatibleWithPrinter(f, r.printer) {
			r.warnings = append(r.warnings, fmt.Sprintf("filament %d %q is not marked compatible with %q", i+1, f.Name, r.printer.Name))
		}
		r.filaments = append(r.filaments, f)
	}
	r.bedType = req.BedType
	if r.bedType == "" {
		r.bedType = DefaultBedType(r.printer)
	} else if r.bedType, err = domain.ParseBedType(string(req.BedType)); err != nil {
		return nil, err
	}
	r.brim = domain.BrimNone
	if req.Brim != "" {
		if r.brim, err = domain.ParseBrimType(string(req.Brim)); err != nil {
			return nil, err
		}
	}
	// Print::validate rejects a plate a filament has no temperature for; say
	// which filament up front.
	key := BedTempKey(r.bedType)
	for i, f := range r.filaments {
		if t := f.Strings(key); len(t) > 0 && strings.TrimSpace(t[0]) == "0" {
			return nil, domain.Invalidf("filament %d %q does not support the %s (%s = 0)", i+1, f.Name, r.bedType, key)
		}
	}
	return r, nil
}

// Slice slices the request's models. On a slicer failure the error is a
// *SliceError and the Result is still returned with the log path.
func (s *Slicer) Slice(ctx context.Context, req domain.SliceRequest) (*domain.SliceResult, error) {
	if err := s.Available(ctx); err != nil {
		return nil, err
	}
	if len(req.Models) == 0 {
		return nil, domain.Invalidf("no model given")
	}
	models := make([]string, len(req.Models))
	for i, m := range req.Models {
		abs, err := filepath.Abs(m)
		if err != nil {
			return nil, err
		}
		if fi, err := os.Stat(abs); err != nil || fi.IsDir() {
			return nil, domain.Invalidf("model %q: not a readable file", m)
		}
		models[i] = abs
	}
	for k, v := range req.Overrides {
		if !overrideKey.MatchString(k) {
			return nil, domain.Invalidf("override %q: not a setting key", k)
		}
		if k == "curr_bed_type" {
			return nil, domain.Invalidf("set the bed type with bed_type, not an override")
		}
		if k == "brim_type" {
			return nil, domain.Invalidf("set the brim with brim, not an override")
		}
		if v == "" {
			return nil, domain.Invalidf("override %q: empty value", k)
		}
	}
	for _, id := range req.FilamentIDs {
		if id < 1 || id > max(len(req.Filaments), 1) {
			return nil, domain.Invalidf("filament id %d out of range", id)
		}
	}

	r, err := s.resolve(&req)
	if err != nil {
		return nil, err
	}

	outDir := req.OutputDir
	if outDir == "" {
		if outDir, err = os.MkdirTemp("", "replicator-slice-*"); err != nil {
			return nil, err
		}
	} else {
		if outDir, err = filepath.Abs(outDir); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return nil, err
		}
	}
	// A stale result.json would be read as this run's outcome.
	resultPath := filepath.Join(outDir, "result.json")
	if err := os.Remove(resultPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	// Private working directory: preset files, the CLI's --datadir (so it
	// never touches the GUI's ~/.config/ElegooSlicer) and its cwd.
	work, err := os.MkdirTemp("", "replicator-slicer-work-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	writePreset := func(p *Preset, file string) (string, error) {
		b, err := p.fileJSON()
		if err != nil {
			return "", err
		}
		path := filepath.Join(work, file)
		return path, os.WriteFile(path, b, 0o644)
	}
	machineFile, err := writePreset(r.printer, "machine.json")
	if err != nil {
		return nil, err
	}
	processFile, err := writePreset(r.process, "process.json")
	if err != nil {
		return nil, err
	}
	var filamentFiles []string
	for i, f := range r.filaments {
		path, err := writePreset(f, fmt.Sprintf("filament_%d.json", i+1))
		if err != nil {
			return nil, err
		}
		filamentFiles = append(filamentFiles, path)
	}
	dataDir := filepath.Join(work, "data")
	if err := os.Mkdir(dataDir, 0o755); err != nil {
		return nil, err
	}
	logPath := filepath.Join(work, "slicer.log")

	name := req.Name
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(models[0]), filepath.Ext(models[0]))
	}
	name = strings.TrimSuffix(filepath.Base(name), ".gcode.3mf")
	threeMF := name + ".gcode.3mf"

	args := []string{
		"--datadir", dataDir,
		"--logfile", logPath,
		"--load-settings", machineFile + ";" + processFile,
		"--load-filaments", strings.Join(filamentFiles, ";"),
		"--curr-bed-type", string(r.bedType),
		"--brim-type", string(r.brim),
	}
	if len(req.FilamentIDs) > 0 {
		ids := make([]string, len(req.FilamentIDs))
		for i, id := range req.FilamentIDs {
			ids[i] = strconv.Itoa(id)
		}
		args = append(args, "--load-filament-ids", strings.Join(ids, ","))
	}
	boolArg := func(flag string, v *bool) {
		if v != nil {
			args = append(args, flag, map[bool]string{false: "0", true: "1"}[*v])
		}
	}
	boolArg("--arrange", req.Arrange)
	boolArg("--orient", req.Orient)
	keys := make([]string, 0, len(req.Overrides))
	for k := range req.Overrides {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		// DynamicConfig::read_cli maps key_name to --key-name.
		args = append(args, "--"+strings.ReplaceAll(k, "_", "-")+"="+req.Overrides[k])
	}
	args = append(args, "--slice", "0", "--outputdir", outDir)
	if !req.SkipThreeMF {
		// The CLI prepends --outputdir to this name (ElegooSlicer.cpp,
		// export_3mf_file = outfile_dir + "/" + export_3mf_file), so it must
		// be a bare file name.
		args = append(args, "--export-3mf", threeMF)
	}
	args = append(args, models...)

	cmd := exec.CommandContext(ctx, s.binary, args...)
	cmd.Dir = work
	cmd.WaitDelay = 5 * time.Second
	output, runErr := cmd.CombinedOutput()

	res := &domain.SliceResult{
		OutputDir: outDir,
		LogPath:   filepath.Join(outDir, "slicer.log"),
		Printer:   r.printer.Name,
		Process:   r.process.Name,
		BedType:   r.bedType,
		Brim:      r.brim,
		Overrides: req.Overrides,
		Warnings:  r.warnings,
	}
	for _, f := range r.filaments {
		res.Filaments = append(res.Filaments, f.Name)
	}
	logText, _ := os.ReadFile(logPath)
	logText = append(logText, output...)
	_ = os.WriteFile(res.LogPath, logText, 0o644)

	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	b, err := os.ReadFile(resultPath)
	if err != nil {
		// Argument errors exit before result.json, followed by the help text.
		se := &SliceError{Code: exitCode(runErr), Message: fmt.Sprintf("no result.json (%v)", runErr), Log: tail(string(logText), 15)}
		for _, line := range strings.Split(string(output), "\n") {
			if strings.HasPrefix(line, "Invalid ") || strings.HasPrefix(line, "Need values") {
				se.Message, se.Log = strings.TrimSpace(line), nil
				break
			}
		}
		return res, se
	}
	var rf resultFile
	if err := json.Unmarshal(b, &rf); err != nil {
		return res, fmt.Errorf("parsing result.json: %w", err)
	}
	if rf.ReturnCode != 0 {
		return res, &SliceError{Code: rf.ReturnCode, Message: rf.ErrorString, Log: tail(string(logText), 15)}
	}

	for _, sp := range rf.SlicedPlates {
		pl, err := ParseGCode(filepath.Join(outDir, fmt.Sprintf("plate_%d.gcode", sp.ID)))
		if err != nil {
			return res, err
		}
		pl.Index = sp.ID
		pl.Warning = sp.WarningMessage
		res.Plates = append(res.Plates, *pl)
	}
	if len(res.Plates) == 0 {
		return res, &SliceError{Code: 0, Message: "slicer reported success but sliced no plate", Log: tail(string(logText), 15)}
	}
	res.GCodePath = res.Plates[0].GCodePath
	if !req.SkipThreeMF {
		res.ThreeMFPath = filepath.Join(outDir, threeMF)
		// Keep the overrides, brim and other changes in the GUI.
		forced := []string{"brim_type"}
		for k := range req.Overrides {
			forced = append(forced, k)
		}
		cat, err := s.Catalog()
		if err != nil {
			return res, err
		}
		warns, err := recordDifferences(res.ThreeMFPath, cat, r, forced)
		if err != nil {
			return res, fmt.Errorf("recording changed settings in %s: %w", threeMF, err)
		}
		res.Warnings = append(res.Warnings, warns...)
	}
	for _, pl := range res.Plates {
		res.EstimatedTime += pl.EstimatedTime
		res.Layers += pl.Layers
		res.TotalFilamentG += pl.TotalFilamentG
		for i, g := range pl.FilamentUsedG {
			for len(res.FilamentUsedG) <= i {
				res.FilamentUsedG = append(res.FilamentUsedG, 0)
			}
			res.FilamentUsedG[i] += g
		}
		if pl.Warning != "" {
			res.Warnings = append(res.Warnings, fmt.Sprintf("plate %d: %s", pl.Index, pl.Warning))
		}
		if !pl.HasThumbnail {
			res.Warnings = append(res.Warnings, fmt.Sprintf("plate %d: G-code has no thumbnail (the CLI renders thumbnails only with an OpenGL context)", pl.Index))
		}
	}
	res.Warnings = appendUnique(res.Warnings, logWarnings(string(logText))...)
	return res, nil
}

var logWarning = regexp.MustCompile(`found (?:NON_CRITICAL )?slicing warnings: (.*?)(?:, no_check=\d+)?$`)

// logWarnings collects the slicing warnings the CLI logs (one per line);
// result.json keeps only the last one per plate.
func logWarnings(log string) []string {
	var out []string
	for _, line := range strings.Split(log, "\n") {
		if m := logWarning.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

func appendUnique(list []string, items ...string) []string {
	for _, it := range items {
		dup := false
		for _, l := range list {
			if strings.Contains(l, it) {
				dup = true
				break
			}
		}
		if !dup {
			list = append(list, it)
		}
	}
	return list
}

func tail(s string, n int) []string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		c := ee.ExitCode()
		if c > 127 {
			c -= 256 // the CLI returns negative CLI_* codes
		}
		return c
	}
	return 0
}
