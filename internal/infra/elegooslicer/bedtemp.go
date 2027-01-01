package elegooslicer

import (
	"strconv"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// DefaultBedType is Preset::get_default_bed_type (Preset.cpp): the machine
// preset's default_bed_type parsed as the enum number; when that is missing
// or invalid the result is the High Temp (smooth PEI) plate. (The Bambu
// model-id special cases there do not apply to non-BBL printers.) The CC2
// sets default_bed_type "4", the Textured PEI Plate.
func DefaultBedType(printer *Preset) domain.BedType {
	s := strings.TrimSpace(printer.String("default_bed_type"))
	// atoi semantics: leading digits only.
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	// The enum starts at 1 (0 is btDefault); BedTypes lists it from 1 on.
	if n, err := strconv.Atoi(s[:end]); err == nil && n > 0 && n <= len(domain.BedTypes()) {
		return domain.BedTypes()[n-1]
	}
	return domain.BedHighTempPlate
}

// BedTempKey is get_bed_temp_key (PrintConfig.hpp): the filament setting that
// holds the bed temperature for this plate. Add "_initial_layer" for the
// first layer (get_bed_temp_1st_layer_key).
func BedTempKey(bt domain.BedType) string {
	switch bt {
	case domain.BedSupertackPlate:
		return "supertack_plate_temp"
	case domain.BedCoolPlate:
		return "cool_plate_temp"
	case domain.BedTexturedCoolPlate:
		return "textured_cool_plate_temp"
	case domain.BedEngineeringPlate:
		return "eng_plate_temp"
	case domain.BedHighTempPlate:
		return "hot_plate_temp"
	case domain.BedTexturedPEIPlate:
		return "textured_plate_temp"
	}
	return ""
}
