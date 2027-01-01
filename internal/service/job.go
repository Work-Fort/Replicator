package service

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// JobConfig configures a JobService. Every port is required.
type JobConfig struct {
	// Prints checks that the printer is idle and starts the print.
	Prints *PrintService
	// Canvas reads the spools, to match filament presets to them.
	Canvas domain.CanvasReader
	// Uploads sends a file of this host to the printer.
	Uploads domain.FileUploader
	// Slicer and Presets are the slicer on this host.
	Slicer  domain.Slicer
	Presets domain.PresetLister
	// Local looks at the files on this host that are to be uploaded.
	Local domain.LocalFiles
}

// JobService gets a job from this host to the printer: it slices here,
// uploads the G-code and starts the print. It runs where the slicer and the
// model files are; the printer's side of every step goes through its ports.
type JobService struct {
	cfg    JobConfig
	prints *PrintService
}

// NewJobService returns a JobService over cfg's ports.
func NewJobService(cfg JobConfig) *JobService {
	return &JobService{cfg: cfg, prints: cfg.Prints}
}

// Uploaded is an uploaded file.
type Uploaded struct {
	Name  string
	Bytes int64
}

// Upload sends a local file to the printer's internal storage as name (the
// file's own name if empty). progress, if set, is called as the bytes go
// out. It uploads while the printer prints, but not over the file being
// printed (see PrintService.CheckUpload).
func (s *JobService) Upload(ctx context.Context, localPath, name string, progress func(name string, sent, size int64)) (Uploaded, error) {
	return s.upload(ctx, localPath, name, s.prints.CheckUpload, progress)
}

// upload is Upload with the check of the printer given: check is asked about
// the file's name on the printer before any of it is sent.
func (s *JobService) upload(ctx context.Context, localPath, name string,
	check func(ctx context.Context, name string) error, progress func(name string, sent, size int64)) (Uploaded, error) {
	var out Uploaded
	if !filepath.IsAbs(localPath) {
		return out, domain.Invalidf("path %q must be absolute", localPath)
	}
	size, err := s.cfg.Local.Size(ctx, localPath)
	if err != nil {
		return out, err
	}
	if name == "" {
		name = filepath.Base(localPath)
	}
	out.Name, out.Bytes = name, size
	if err := check(ctx, name); err != nil {
		return out, err
	}
	err = s.cfg.Uploads.UploadFile(ctx, localPath, name, &domain.UploadOptions{Progress: func(sent, size int64) bool {
		if progress != nil {
			progress(name, sent, size)
		}
		return true
	}})
	return out, err
}

// FilamentsForSpools picks a filament preset for each spool from the
// spool's material, as ElegooSlicer does (PrinterMmsManager). printer is the
// machine preset the filaments must be compatible with (default
// domain.DefaultPrinterPreset).
func (s *JobService) FilamentsForSpools(ctx context.Context, printer string, spools []int) ([]string, error) {
	cv, err := s.cfg.Canvas.CanvasStatus(ctx)
	if err != nil {
		return nil, domain.Explain(err, "reading Canvas status")
	}
	if _, ok := cv.ConnectedCanvas(); !ok {
		return nil, domain.Invalidf("spools were given but no Canvas is connected")
	}
	if printer == "" {
		printer = domain.DefaultPrinterPreset
	}
	presets, err := s.cfg.Presets.ListPresets(ctx, domain.KindFilament, printer)
	if err != nil {
		return nil, err
	}
	cands := filamentCandidates(presets)
	var out []string
	for _, n := range spools {
		var tray *domain.Tray
		for i, t := range cv.CanvasList[0].TrayList {
			if t.TrayID == n-1 {
				tray = &cv.CanvasList[0].TrayList[i]
			}
		}
		if tray == nil || tray.Status == 0 {
			return nil, domain.Invalidf("Spool %d is empty or missing", n) //nolint:staticcheck // ST1005: "Spool N" is the name users know
		}
		name, ok := matchFilamentPreset(*tray, cands)
		if !ok {
			return nil, domain.Invalidf("no filament preset matches Spool %d (%s %s); pass filaments explicitly", n, tray.FilamentType, tray.FilamentName)
		}
		out = append(out, name)
	}
	return out, nil
}

// PrintFileEvents reports the stages of PrintFile. Nil fields are skipped.
type PrintFileEvents struct {
	Slicing   func()
	Uploading func(name string, sent, size int64)
	Starting  func()
	Printing  func()
}

// PrintFileResult is how far PrintFile got.
type PrintFileResult struct {
	// Slice is nil until the models were sliced.
	Slice *domain.SliceResult
	// Uploaded is the file's name on the printer, once it is there.
	Uploaded string
	Start    StartedPrint
}

// PrintFile slices models, uploads the G-code and starts printing it. The
// plate of o also sets the slicer's bed type (spec.BedType is ignored), and
// filament presets default to the ones matching the chosen spools.
func (s *JobService) PrintFile(ctx context.Context, spec SliceSpec, o StartOptions, ev PrintFileEvents) (PrintFileResult, error) {
	var out PrintFileResult
	_, bed, err := PlateLayout(o.Plate)
	if err != nil {
		return out, err
	}
	spec.BedType = string(bed)
	sreq, err := spec.Request()
	if err != nil {
		return out, err
	}
	// Fail before slicing if the print could not start anyway.
	if err := s.prints.WaitIdle(ctx, 1); err != nil {
		return out, err
	}
	if len(o.Spools) == 0 {
		if cv, err := s.cfg.Canvas.CanvasStatus(ctx); err == nil {
			if _, ok := cv.ConnectedCanvas(); ok {
				return out, domain.Invalidf("a Canvas is connected: give spools, one per filament (see get_spools)")
			}
		}
	}
	if len(sreq.Filaments) == 0 && len(o.Spools) > 0 {
		if sreq.Filaments, err = s.FilamentsForSpools(ctx, spec.Printer, o.Spools); err != nil {
			return out, err
		}
	}
	if len(sreq.Filaments) > 0 && len(o.Spools) > 0 && len(sreq.Filaments) != len(o.Spools) {
		return out, domain.Invalidf("%d filaments but %d spools: give one spool per filament", len(sreq.Filaments), len(o.Spools))
	}

	if ev.Slicing != nil {
		ev.Slicing()
	}
	res, err := s.cfg.Slicer.Slice(ctx, sreq)
	if err != nil {
		return out, err
	}
	out.Slice = res

	name := spec.Name
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(spec.Models[0]), filepath.Ext(spec.Models[0]))
	}
	if !strings.HasSuffix(name, ".gcode") { // ElegooSlicer PrintSendDialogEx::onPrint
		name += ".gcode"
	}
	// An upload alone is let through during a print, but this one is only to
	// be started: if the printer became busy while slicing, send nothing.
	idle := func(ctx context.Context, _ string) error { return s.prints.WaitIdle(ctx, 1) }
	up, err := s.upload(ctx, res.GCodePath, name, idle, ev.Uploading)
	if err != nil {
		return out, domain.Explain(err, "sliced to %s, but the upload failed", res.GCodePath)
	}
	out.Uploaded = up.Name

	if ev.Starting != nil {
		ev.Starting()
	}
	out.Start, err = s.prints.Start(ctx, up.Name, domain.StorageLocal, "", o)
	if err != nil {
		return out, domain.Explain(err, "uploaded %s, but starting it failed", up.Name)
	}
	if ev.Printing != nil {
		ev.Printing()
	}
	return out, nil
}
