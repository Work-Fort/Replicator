package elegooslicer

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// projectSettingsEntry is the 3MF entry holding the project's full config.
const projectSettingsEntry = "Metadata/project_settings.config"

// keyDifferent is the project config key the GUI reads to tell which settings
// differ from each preset's system preset, the one named in the same slot of
// inherits_group, or the named preset itself when that is a system preset
// (PresetBundle::load_config_file_config reads it into
// `different_settings_to_system`). Entry 0 is the process, then one entry per
// filament, and the last is the printer; each entry is a ";"-separated key
// list.
const keyDifferent = "different_settings_to_system"

// metaKeys are preset file metadata (and per-slot IDs), not settings.
var metaKeys = map[string]bool{
	keyName: true, keyType: true, keyFrom: true, keyInherits: true,
	keyInstantiation: true, keyVersion: true,
	"print_settings_id": true, "filament_settings_id": true, "printer_settings_id": true,
}

// kindKeys returns every setting key that any preset of a kind sets. It tells
// which of the three config sections (process, filament, printer) a key
// belongs to.
func (c *Catalog) kindKeys(kind domain.PresetKind) map[string]bool {
	keys := map[string]bool{}
	for _, p := range c.presets[kind] {
		for k := range p.Config {
			if !metaKeys[k] {
				keys[k] = true
			}
		}
	}
	return keys
}

// cliRewritten are keys the CLI writes in another format than the presets
// hold (a size without its image type, "x" for ","), so a comparison can't
// tell a change from a reformat. We never set them.
var cliRewritten = map[string]bool{"thumbnails": true, "best_object_pos": true}

// toolKeys are keys we set ourselves that no preset sets, so the presets
// can't tell which section they belong to.
var toolKeys = map[string]domain.PresetKind{"brim_type": domain.KindProcess}

// jsonEqual compares two JSON values semantically, ignoring how the CLI
// serializes them: a one-element array equals its element, and numbers
// compare by value ("1" = "1.0").
func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return canon(x) == canon(y)
}

func canon(v any) string {
	if arr, ok := v.([]any); ok {
		if len(arr) == 1 {
			return canon(arr[0])
		}
		parts := make([]string, len(arr))
		for i, e := range arr {
			parts[i] = canon(e)
		}
		return "[" + strings.Join(parts, "\x00") + "]"
	}
	if s, ok := v.(string); ok {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return strconv.FormatFloat(f, 'g', -1, 64)
		}
		return s
	}
	return fmt.Sprint(v)
}

// element returns element i of a JSON array, or the value itself when it is
// not an array (a filament key is a one-element array in a filament preset and
// has one element per filament in the project config).
func element(raw json.RawMessage, i int) (json.RawMessage, bool) {
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) != nil {
		return raw, true
	}
	if i < len(arr) {
		return arr[i], true
	}
	return nil, false
}

// systemBase is the preset the GUI records differences against: the system
// preset itself, or a user preset's system ancestor (its inherits_group entry
// in the 3MF). It is PresetCollection::get_selected_preset_parent, which
// PresetBundle::full_fff_config diffs the edited preset with. A user preset
// with no system ancestor is its own base.
func (c *Catalog) systemBase(p *Preset) *Preset {
	if p.System || p.SystemName == "" {
		return p
	}
	if base, ok := c.presets[p.Kind][p.SystemName]; ok {
		return base
	}
	return p
}

// differentSettings computes, for the exported project config, the keys whose
// value differs from each preset's system base (systemBase), as the GUI
// records them: [process, filament 1..n, printer]. On load the GUI rebuilds
// each preset from that system base and keeps only the listed keys from the
// 3MF (PresetCollection::load_external_preset →
// update_non_diff_values_to_base_config), so a user preset's own values must
// be listed too, not just the request's changes. A key the system base doesn't
// set (its built-in default applies) is listed when the named preset sets it,
// since the default can't be compared here; listing a key only keeps the
// 3MF's value, which is the one sliced. A key no preset sets counts as
// different only when it is in forced: the request's overrides and brim.
func differentSettings(cat *Catalog, cfg map[string]json.RawMessage, r *resolved, forced []string) ([]string, []string) {
	var warnings []string
	n := len(r.filaments)
	sets := make([]map[string]bool, n+2)
	proc, mach := map[string]bool{}, map[string]bool{}
	for i := range sets {
		sets[i] = map[string]bool{}
	}
	diffAgainst := func(p *Preset, keys map[string]bool, idx int, vector bool, into map[string]bool) {
		base := cat.systemBase(p)
		for k := range keys {
			if metaKeys[k] || cliRewritten[k] {
				continue
			}
			got, ok := cfg[k]
			if !ok {
				continue
			}
			want, has := base.Config[k]
			if !has {
				// The base has the built-in default. A key the preset sets
				// over it is recorded; otherwise only forced keys are.
				if _, set := p.Config[k]; set {
					into[k] = true
				}
				continue
			}
			if vector {
				g, ok := element(got, idx)
				if !ok {
					continue
				}
				w, _ := element(want, 0)
				if !jsonEqual(g, w) {
					into[k] = true
				}
				continue
			}
			if !jsonEqual(got, want) {
				into[k] = true
			}
		}
	}
	procKeys, machKeys, filKeys := cat.kindKeys(domain.KindProcess), cat.kindKeys(domain.KindMachine), cat.kindKeys(domain.KindFilament)
	for k := range r.process.Config {
		procKeys[k] = true
	}
	for k := range r.printer.Config {
		machKeys[k] = true
	}
	diffAgainst(r.process, procKeys, 0, false, proc)
	diffAgainst(r.printer, machKeys, 0, false, mach)
	for i, f := range r.filaments {
		for k := range f.Config {
			filKeys[k] = true
		}
		diffAgainst(f, filKeys, i, true, sets[1+i])
	}
	// Forced keys the presets don't set: place by the section that knows them.
	for _, k := range forced {
		if _, ok := cfg[k]; !ok {
			continue
		}
		kind, known := toolKeys[k]
		switch {
		case procKeys[k] || (known && kind == domain.KindProcess):
			proc[k] = true
		case filKeys[k]:
			for i := range r.filaments {
				sets[1+i][k] = true
			}
		case machKeys[k]:
			mach[k] = true
		default:
			warnings = append(warnings, fmt.Sprintf("setting %q is in no process, filament or printer preset: not recorded as changed in the .gcode.3mf, so the GUI may reset it", k))
		}
	}
	sets[0], sets[n+1] = proc, mach
	out := make([]string, n+2)
	for i, s := range sets {
		out[i] = joinKeys(s)
	}
	return out, warnings
}

func joinKeys(s map[string]bool) string {
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return strings.Join(keys, ";")
}

// mergeEntries unions computed entries into the existing ones (which the CLI
// wrote), per slot. An existing array of another length is replaced.
func mergeEntries(existing, computed []string) []string {
	out := make([]string, len(computed))
	for i, c := range computed {
		s := map[string]bool{}
		if len(existing) == len(computed) {
			for _, k := range strings.Split(existing[i], ";") {
				if k != "" {
					s[k] = true
				}
			}
		}
		for _, k := range strings.Split(c, ";") {
			if k != "" {
				s[k] = true
			}
		}
		out[i] = joinKeys(s)
	}
	return out
}

// setDifferent rewrites the keyDifferent value in the project config text
// in place, keeping every other byte (key order, indentation) as the CLI wrote.
func setDifferent(data []byte, entries []string) ([]byte, error) {
	marker := []byte(`"` + keyDifferent + `"`)
	i := bytes.Index(data, marker)
	if i < 0 {
		return nil, errors.New("no " + keyDifferent + " in project_settings.config")
	}
	start := i + len(marker)
	for start < len(data) && (data[start] == ' ' || data[start] == '\t' || data[start] == ':') {
		start++
	}
	dec := json.NewDecoder(bytes.NewReader(data[start:]))
	var old json.RawMessage
	if err := dec.Decode(&old); err != nil {
		return nil, err
	}
	end := start + int(dec.InputOffset())
	var b bytes.Buffer
	b.WriteString("[")
	for j, e := range entries {
		if j > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n\t\t")
		s, _ := json.Marshal(e)
		b.Write(s)
	}
	b.WriteString("\n\t]")
	return append(append(data[:start:start], b.Bytes()...), data[end:]...), nil
}

// recordDifferences rewrites the .gcode.3mf so the GUI keeps the settings that
// differ from the system presets. The CLI writes empty
// different_settings_to_system entries, so the GUI rebuilds every preset from
// its system preset and drops the overrides, the brim, a user preset's own
// values and anything else changed. Every other entry (the G-code and its md5
// included) is copied as it is.
func recordDifferences(path string, cat *Catalog, r *resolved, forced []string) ([]string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()
	var cfgFile *zip.File
	for _, f := range zr.File {
		if f.Name == projectSettingsEntry {
			cfgFile = f
		}
	}
	if cfgFile == nil {
		return nil, errors.New("no " + projectSettingsEntry + " in the .gcode.3mf")
	}
	rc, err := cfgFile.Open()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	_, err = buf.ReadFrom(rc)
	_ = rc.Close()
	if err != nil {
		return nil, err
	}
	data := buf.Bytes()
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing project_settings.config: %w", err)
	}
	var existing []string
	if raw, ok := cfg[keyDifferent]; ok {
		_ = json.Unmarshal(raw, &existing)
	}
	computed, warnings := differentSettings(cat, cfg, r, forced)
	data, err = setDifferent(data, mergeEntries(existing, computed))
	if err != nil {
		return nil, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".3mf-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	zw := zip.NewWriter(tmp)
	for _, f := range zr.File {
		if f == cfgFile {
			h := f.FileHeader
			h.CompressedSize64, h.UncompressedSize64, h.CRC32 = 0, 0, 0
			w, err := zw.CreateHeader(&h)
			if err == nil {
				_, err = w.Write(data)
			}
			if err != nil {
				return nil, err
			}
			continue
		}
		if err := zw.Copy(f); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return nil, err
	}
	return warnings, os.Rename(tmp.Name(), path)
}
