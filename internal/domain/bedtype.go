package domain

import (
	"fmt"
	"strconv"
	"strings"
)

// BedType is a value of the curr_bed_type setting, spelled as the slicer
// serializes it (s_keys_map_BedType in PrintConfig.cpp).
type BedType string

const (
	BedCoolPlate         BedType = "Cool Plate"
	BedEngineeringPlate  BedType = "Engineering Plate"
	BedHighTempPlate     BedType = "High Temp Plate"
	BedTexturedPEIPlate  BedType = "Textured PEI Plate"
	BedTexturedCoolPlate BedType = "Textured Cool Plate"
	BedSupertackPlate    BedType = "Supertack Plate"
)

// bedTypesByEnum is indexed by the BedType enum value (PrintConfig.hpp:
// btDefault, btPC, btEP, btPEI, btPTE, btPCT, btSuperTack), which is what a
// machine preset's numeric default_bed_type refers to.
var bedTypesByEnum = []BedType{
	"", BedCoolPlate, BedEngineeringPlate, BedHighTempPlate,
	BedTexturedPEIPlate, BedTexturedCoolPlate, BedSupertackPlate,
}

// BedTypes lists the selectable bed types.
func BedTypes() []BedType { return append([]BedType(nil), bedTypesByEnum[1:]...) }

// bedTypeLabels are the GUI labels (enum_labels of curr_bed_type).
var bedTypeLabels = map[string]BedType{
	"smooth cool plate":                  BedCoolPlate,
	"smooth pei plate / high temp plate": BedHighTempPlate,
	"smooth pei plate":                   BedHighTempPlate,
	"cool plate (supertack)":             BedSupertackPlate,
}

// ParseBedType accepts the serialized names ("Textured PEI Plate"), the GUI
// labels ("Smooth PEI Plate / High Temp Plate"), case-insensitively, or the
// enum number.
func ParseBedType(s string) (BedType, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	for _, bt := range bedTypesByEnum[1:] {
		if t == strings.ToLower(string(bt)) {
			return bt, nil
		}
	}
	if bt, ok := bedTypeLabels[t]; ok {
		return bt, nil
	}
	if n, err := strconv.Atoi(t); err == nil && n > 0 && n < len(bedTypesByEnum) {
		return bedTypesByEnum[n], nil
	}
	return "", fmt.Errorf("unknown bed type %q (want one of %q)", s, BedTypes())
}
