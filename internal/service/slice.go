package service

import (
	"path/filepath"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// SliceSpec is a slicing job as a caller words it: the plate and brim are
// still names. Request checks it and turns it into a domain.SliceRequest.
type SliceSpec struct {
	// Models are absolute paths of STL, STEP, OBJ or 3MF files.
	Models      []string
	Printer     string
	Process     string
	Filaments   []string
	FilamentIDs []int
	// BedType is the slicer plate type by name; empty for the printer's.
	BedType string
	// Brim is the brim_type by name; empty for the default.
	Brim      string
	Overrides map[string]string
	OutputDir string
	Name      string
	Arrange   *bool
	Orient    *bool
}

// Request checks the spec and returns the slicing request for it.
func (in SliceSpec) Request() (domain.SliceRequest, error) {
	req := domain.SliceRequest{
		Models: in.Models, Printer: in.Printer, Process: in.Process, Filaments: in.Filaments,
		FilamentIDs: in.FilamentIDs, Overrides: in.Overrides, OutputDir: in.OutputDir, Name: in.Name,
		Arrange: in.Arrange, Orient: in.Orient,
	}
	if len(in.Models) == 0 {
		return req, domain.Invalidf("models: at least one model file is required")
	}
	for _, m := range in.Models {
		if !filepath.IsAbs(m) {
			return req, domain.Invalidf("model path %q must be absolute", m)
		}
	}
	if in.BedType != "" {
		bt, err := domain.ParseBedType(in.BedType)
		if err != nil {
			return req, err
		}
		req.BedType = bt
	}
	if in.Brim != "" {
		bt, err := domain.ParseBrimType(in.Brim)
		if err != nil {
			return req, err
		}
		req.Brim = bt
	}
	return req, nil
}
