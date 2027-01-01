package service

import (
	"math"
	"sort"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Matching a Canvas spool to a filament preset, ported from ElegooSlicer's
// PrinterMmsManager (src/slic3r/Utils/Elegoo/PrinterMmsManager.cpp):
// standardizeFilamentName, buildPresetFilamentMap and matchFilamentPreset.
// The slicer uses it to pick the preset for each Canvas tray.

const printerVendor = "Elegoo"

// standardizeFilamentName upper-cases a name and strips the vendor, the word
// GENERIC and any "@..." suffix, then turns dashes into spaces.
func standardizeFilamentName(name, vendor string) string {
	s := strings.TrimSpace(strings.ToUpper(name))
	if v := strings.TrimSpace(strings.ToUpper(vendor)); v != "" && strings.Contains(s, v) {
		s = strings.TrimSpace(strings.ReplaceAll(s, v, ""))
	}
	if strings.Contains(s, "GENERIC") {
		s = strings.TrimSpace(strings.ReplaceAll(s, "GENERIC", ""))
	}
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(strings.ReplaceAll(s, "-", " "))
}

type presetCandidate struct {
	name, vendor, typ string // vendor is the source: "Elegoo" or "GENERIC"
	alias             string
	priority          int
}

// filamentCandidates is buildPresetFilamentMap: vendor filaments (priority
// 1), the vendor's generic filaments (2) and the Orca library's generic
// filaments (3), keyed by standardized alias. presets must already be the
// filaments compatible with the printer.
func filamentCandidates(presets []domain.PresetInfo) map[string][]presetCandidate {
	out := map[string][]presetCandidate{}
	add := func(p domain.PresetInfo, vendor string, prio int) {
		alias := p.Name
		if i := strings.IndexByte(alias, '@'); i >= 0 {
			alias = strings.TrimSpace(alias[:i])
		}
		c := presetCandidate{name: p.Name, vendor: vendor, typ: p.FilamentType, alias: alias, priority: prio}
		key := standardizeFilamentName(alias, vendor)
		out[key] = append(out[key], c)
	}
	for _, pass := range []struct {
		bundle, vendor string
		generic        bool
		prio           int
	}{
		{printerVendor, printerVendor, false, 1},
		{printerVendor, "GENERIC", true, 2},
		{"OrcaFilamentLibrary", "GENERIC", true, 3},
	} {
		for _, p := range presets {
			if !p.System || p.Vendor != pass.bundle || p.FilamentType == "" {
				continue
			}
			if strings.Contains(strings.ToUpper(p.Name), "GENERIC") != pass.generic {
				continue
			}
			add(p, pass.vendor, pass.prio)
		}
	}
	return out
}

// matchFilamentPreset is PrinterMmsManager::matchFilamentPreset: match the
// tray's standardized name first (preferring the tray brand's vendor, then
// the lowest priority); failing that, a preset whose name equals the tray's
// type (or vice versa); failing that, any preset of the same type.
func matchFilamentPreset(tray domain.Tray, cands map[string][]presetCandidate) (string, bool) {
	if tray.FilamentName == "" {
		return "", false
	}
	name := standardizeFilamentName(tray.FilamentName, tray.Brand)
	typ := strings.TrimSpace(strings.ToUpper(tray.FilamentType))
	brand := strings.TrimSpace(strings.ToUpper(tray.Brand))
	vendorMatch := func(c presetCandidate) bool {
		return brand != "" && strings.TrimSpace(strings.ToUpper(c.vendor)) == brand
	}
	better := func(c, cur presetCandidate) bool {
		if vendorMatch(c) != vendorMatch(cur) {
			return vendorMatch(c)
		}
		return c.priority < cur.priority
	}
	none := presetCandidate{priority: math.MaxInt}

	if list := cands[name]; len(list) > 0 {
		best := none
		for _, c := range list {
			if vendorMatch(c) && c.priority < best.priority {
				best = c
			}
		}
		if best.name != "" {
			return best.name, true
		}
		for _, c := range list {
			if c.priority < best.priority {
				best = c
			}
		}
		return best.name, true
	}
	if typ == "" {
		return "", false
	}

	keys := make([]string, 0, len(cands)) // std::map iterates in key order
	for k := range cands {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	best, fallback := none, none
	for _, k := range keys {
		for _, c := range cands[k] {
			pstd := standardizeFilamentName(c.alias, tray.Brand)
			ptyp := strings.TrimSpace(strings.ToUpper(c.typ))
			if typ == pstd || name == ptyp {
				if better(c, best) {
					best = c
				}
				continue
			}
			if ptyp == typ && better(c, fallback) {
				fallback = c
			}
		}
	}
	if best.name != "" {
		return best.name, true
	}
	return fallback.name, fallback.name != ""
}

// WantFilament says whether a filament preset belongs in the default
// listing: Elegoo-brand filaments and user presets, plus Generic ones when
// asked.
func WantFilament(p domain.PresetInfo, generic bool) bool {
	if !p.System || strings.EqualFold(p.FilamentVendor, printerVendor) {
		return true
	}
	return generic && strings.EqualFold(p.FilamentVendor, "Generic")
}
