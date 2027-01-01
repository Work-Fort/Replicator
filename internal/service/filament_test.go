package service

import (
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestStandardizeFilamentName(t *testing.T) {
	for _, tc := range [][3]string{
		{"Elegoo PLA+ @ECC2", "Elegoo", "PLA+"},
		{"Generic PETG-HF @System", "", "PETG HF"},
		{"elegoo rapid petg", "ELEGOO", "RAPID PETG"},
		{"PLA", "", "PLA"},
	} {
		if got := standardizeFilamentName(tc[0], tc[1]); got != tc[2] {
			t.Errorf("standardize(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

func TestMatchFilamentPreset(t *testing.T) {
	cands := filamentCandidates(filamentPresets)
	for _, tc := range []struct {
		tray domain.Tray
		want string
	}{
		{domain.Tray{Brand: "ELEGOO", FilamentType: "PLA", FilamentName: "PLA+"}, "Elegoo PLA+ @ECC2"},
		{domain.Tray{Brand: "ELEGOO", FilamentType: "PLA", FilamentName: "PLA Matte"}, "Elegoo PLA Matte @ECC2"},
		{domain.Tray{Brand: "ELEGOO", FilamentType: "PETG", FilamentName: "Rapid PETG"}, "Elegoo Rapid PETG @ECC2"},
		{domain.Tray{Brand: "ELEGOO", FilamentType: "PETG", FilamentName: "PETG"}, "Elegoo PETG @ECC2"},
		// Same standardized name from Elegoo and the generic library: the
		// candidate whose source matches the tray brand wins, else priority.
		{domain.Tray{Brand: "ELEGOO", FilamentType: "PETG", FilamentName: "PETG HF"}, "Elegoo PETG HF @ECC2"},
		{domain.Tray{Brand: "Generic", FilamentType: "PETG", FilamentName: "PETG HF"}, "Generic PETG HF @System"},
		{domain.Tray{FilamentType: "PETG", FilamentName: "PETG HF"}, "Elegoo PETG HF @ECC2"},
		// Unknown name: a preset whose standardized name is the type. Preset
		// names are standardized with the tray's brand, so for an Elegoo
		// tray "Elegoo PLA" qualifies; for another brand only the generic
		// one does (as in ElegooSlicer).
		{domain.Tray{Brand: "ELEGOO", FilamentType: "PLA", FilamentName: "PLA Mystery"}, "Elegoo PLA @ECC2"},
		{domain.Tray{Brand: "Other", FilamentType: "PLA", FilamentName: "Super PLA 2000"}, "Generic PLA @Elegoo Centauri"},
		{domain.Tray{Brand: "Other", FilamentType: "ASA", FilamentName: "Fancy ASA"}, "Generic ASA @System"},
		{domain.Tray{FilamentType: "PLA"}, ""},
		{domain.Tray{FilamentType: "TPU", FilamentName: "Flex"}, ""},
	} {
		got, ok := matchFilamentPreset(tc.tray, cands)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%+v: got %q %v, want %q", tc.tray, got, ok, tc.want)
		}
	}
}

// filamentPresets is a slice of the real CC2 0.4 filament catalog.
var filamentPresets = []domain.PresetInfo{
	{Name: "Elegoo PLA @ECC2", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PLA", FilamentVendor: "Elegoo"},
	{Name: "Elegoo PLA+ @ECC2", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PLA", FilamentVendor: "Elegoo"},
	{Name: "Elegoo PLA Matte @ECC2", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PLA", FilamentVendor: "Elegoo"},
	{Name: "Elegoo Rapid PLA+ @ECC2", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PLA", FilamentVendor: "Elegoo"},
	{Name: "Elegoo PETG @ECC2", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PETG", FilamentVendor: "Elegoo"},
	{Name: "Elegoo PETG HF @ECC2", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PETG", FilamentVendor: "Elegoo"},
	{Name: "Elegoo PETG PRO @ECC2", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PETG", FilamentVendor: "Elegoo"},
	{Name: "Elegoo Rapid PETG @ECC2", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PETG", FilamentVendor: "Elegoo"},
	{Name: "Generic PLA @Elegoo Centauri", Kind: domain.KindFilament, Vendor: "Elegoo", System: true, FilamentType: "PLA", FilamentVendor: "Generic"},
	{Name: "Generic PETG @System", Kind: domain.KindFilament, Vendor: "OrcaFilamentLibrary", System: true, FilamentType: "PETG", FilamentVendor: "Generic"},
	{Name: "Generic PETG HF @System", Kind: domain.KindFilament, Vendor: "OrcaFilamentLibrary", System: true, FilamentType: "PETG", FilamentVendor: "Generic"},
	{Name: "Generic ASA @System", Kind: domain.KindFilament, Vendor: "OrcaFilamentLibrary", System: true, FilamentType: "ASA", FilamentVendor: "Generic"},
	{Name: "Bambu PLA Basic @System", Kind: domain.KindFilament, Vendor: "OrcaFilamentLibrary", System: true, FilamentType: "PLA", FilamentVendor: "Bambu Lab"},
	{Name: "My PETG", Kind: domain.KindFilament, Vendor: "", System: false, FilamentType: "PETG", Inherits: "Elegoo PETG @ECC2"},
}
