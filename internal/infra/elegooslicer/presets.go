package elegooslicer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// orcaFilamentLibrary is PresetBundle::ORCA_FILAMENT_LIBRARY: a vendor bundle
// loaded first, whose filaments other vendors may inherit from.
const orcaFilamentLibrary = "OrcaFilamentLibrary"

// Keys of a preset file that are file metadata rather than settings
// (BBL_JSON_KEY_* in Preset.hpp).
const (
	keyName          = "name"
	keyType          = "type"
	keyFrom          = "from"
	keyInherits      = "inherits"
	keyInstantiation = "instantiation"
	keyVersion       = "version"
)

// Preset is a fully resolved preset: its own keys applied over its whole
// inherits chain, the way PresetBundle::load_vendor_configs_from_json
// (system presets) and PresetCollection::load_presets (user presets) build
// Preset::config. Keys never set anywhere in the chain are left out; the
// slicer fills them with its built-in defaults (PrintConfig.cpp), as the GUI
// does when it starts a root preset from the default preset.
type Preset struct {
	Name   string
	Kind   domain.PresetKind
	Vendor string // vendor bundle name; empty for user presets
	System bool   // false for presets from the user directory
	// Inherits is the preset's direct parent as written in its file.
	Inherits string
	// SystemName is the system preset this preset counts as for
	// compatibility checks: its own name for a system preset, otherwise the
	// nearest system ancestor (the CLI's new_printer_system_name).
	SystemName string
	File       string
	Config     map[string]json.RawMessage
}

// String returns a string setting, or "" when unset or not a string.
func (p *Preset) String(key string) string {
	var s string
	if raw, ok := p.Config[key]; ok && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// Strings returns a vector setting. A scalar string comes back as a
// one-element slice.
func (p *Preset) Strings(key string) []string {
	raw, ok := p.Config[key]
	if !ok {
		return nil
	}
	var v []string
	if json.Unmarshal(raw, &v) == nil {
		return v
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []string{s}
	}
	return nil
}

// alias is Preset::alias: the "alias" key, or the name up to '@', trimmed.
func (p *Preset) alias() string {
	if a := p.String("alias"); a != "" {
		return a
	}
	if i := strings.IndexByte(p.Name, '@'); i >= 0 {
		return strings.TrimRight(p.Name[:i], " \t")
	}
	return p.Name
}

// fileJSON renders the preset as a self-contained JSON file for the CLI's
// --load-settings / --load-filaments. A system preset is written as
// from=system with no inherits, the same form as the full system profiles the
// CLI itself loads from resources/profiles/BBL/machine_full etc.
// (ElegooSlicer.cpp, CLI::run). The CLI then uses the preset's own name as its
// system name. A user preset keeps from=User and inherits=<system parent>.
func (p *Preset) fileJSON() ([]byte, error) {
	out := make(map[string]json.RawMessage, len(p.Config)+4)
	for k, v := range p.Config {
		out[k] = v
	}
	set := func(k, v string) { out[k], _ = json.Marshal(v) }
	set(keyName, p.Name)
	set(keyType, string(p.Kind))
	set(keyInstantiation, "true")
	if p.System {
		set(keyFrom, "system")
		delete(out, keyInherits)
	} else {
		set(keyFrom, "User")
		if p.SystemName != "" {
			set(keyInherits, p.SystemName)
		} else {
			delete(out, keyInherits)
		}
	}
	return json.MarshalIndent(out, "", "\t")
}

func (p *Preset) info() domain.PresetInfo {
	pi := domain.PresetInfo{Name: p.Name, Kind: p.Kind, Vendor: p.Vendor, System: p.System, Inherits: p.Inherits}
	switch p.Kind {
	case domain.KindMachine:
		pi.PrinterModel = p.String("printer_model")
		pi.NozzleDiameter = strings.Join(p.Strings("nozzle_diameter"), ",")
	case domain.KindProcess:
		pi.LayerHeight = p.String("layer_height")
	case domain.KindFilament:
		pi.FilamentType = strings.Join(p.Strings("filament_type"), ",")
		pi.FilamentVendor = strings.Join(p.Strings("filament_vendor"), ",")
	}
	return pi
}

// Catalog holds every selectable preset of an ElegooSlicer data directory.
type Catalog struct {
	presets map[domain.PresetKind]map[string]*Preset
	// excludedFrom is Preset::m_excluded_from for OrcaFilamentLibrary
	// filaments, keyed by preset name.
	excludedFrom map[string]map[string]bool
	// Problems lists presets skipped while loading. The GUI logs these (and
	// for system bundles refuses the whole bundle); we skip just the preset.
	Problems []string
}

// CatalogOptions locates the presets.
type CatalogOptions struct {
	// DataDir is ElegooSlicer's data directory. Default: ~/.config/ElegooSlicer.
	DataDir string
	// User is the subdirectory of DataDir/user to load user presets from.
	// Default "default" (the GUI's folder when not logged in). Set to "-" to
	// skip user presets.
	User string
}

// DefaultDataDir is where ElegooSlicer keeps its data on Linux.
func DefaultDataDir() string {
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "ElegooSlicer")
	}
	return ""
}

func (o CatalogOptions) withDefaults() CatalogOptions {
	if o.DataDir == "" {
		o.DataDir = DefaultDataDir()
	}
	if o.User == "" {
		o.User = "default"
	}
	return o
}

// userFingerprint lists the name, size and modification time of every .json
// file in the user preset directories loadUser reads. It only stats files,
// so it is cheap enough to compare on every Catalog call; a different value
// means a user preset was added, removed or saved.
func userFingerprint(opts CatalogOptions) string {
	opts = opts.withDefaults()
	if opts.User == "-" {
		return ""
	}
	dir := filepath.Join(opts.DataDir, "user", opts.User)
	var b strings.Builder
	for _, kind := range []domain.PresetKind{domain.KindProcess, domain.KindFilament, domain.KindMachine} {
		for _, sub := range []string{filepath.Join(string(kind), "base"), string(kind)} {
			entries, err := os.ReadDir(filepath.Join(dir, sub))
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
					continue
				}
				fi, err := e.Info()
				if err != nil {
					continue
				}
				fmt.Fprintf(&b, "%s/%s\x00%d\x00%d\n", sub, e.Name(), fi.Size(), fi.ModTime().UnixNano())
			}
		}
	}
	return b.String()
}

// LoadCatalog reads the system bundles under DataDir/system and the user
// presets under DataDir/user/<User>. It only reads files.
func LoadCatalog(opts CatalogOptions) (*Catalog, error) {
	opts = opts.withDefaults()
	c := &Catalog{
		presets:      map[domain.PresetKind]map[string]*Preset{domain.KindMachine: {}, domain.KindProcess: {}, domain.KindFilament: {}},
		excludedFrom: map[string]map[string]bool{},
	}
	sysDir := filepath.Join(opts.DataDir, "system")
	vendors, err := listVendors(sysDir)
	if err != nil {
		return nil, err
	}
	if len(vendors) == 0 {
		return nil, fmt.Errorf("no vendor bundles in %s", sysDir)
	}
	// PresetBundle::load_system_presets_from_json loads the Orca filament
	// library first; the other vendors may inherit its filaments.
	var orcaLib map[string]map[string]json.RawMessage
	if slices.Contains(vendors, orcaFilamentLibrary) {
		orcaLib, err = c.loadVendor(sysDir, orcaFilamentLibrary, nil)
		if err != nil {
			return nil, err
		}
	}
	for _, v := range vendors {
		if v == orcaFilamentLibrary {
			continue
		}
		if _, err := c.loadVendor(sysDir, v, orcaLib); err != nil {
			return nil, err
		}
	}
	c.updateLibraryExcludedFrom()
	if opts.User != "-" {
		if err := c.loadUser(filepath.Join(opts.DataDir, "user", opts.User)); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func listVendors(sysDir string) ([]string, error) {
	entries, err := os.ReadDir(sysDir)
	if err != nil {
		return nil, fmt.Errorf("reading system presets: %w", err)
	}
	var vendors []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		if fi, err := os.Stat(filepath.Join(sysDir, name)); err == nil && fi.IsDir() {
			vendors = append(vendors, name)
		}
	}
	sort.Strings(vendors)
	return vendors, nil
}

type subfile struct {
	Name    string `json:"name"`
	SubPath string `json:"sub_path"`
}

type vendorIndex struct {
	MachineModels []subfile `json:"machine_model_list"`
	Processes     []subfile `json:"process_list"`
	Filaments     []subfile `json:"filament_list"`
	Machines      []subfile `json:"machine_list"`
}

func readJSONMap(path string) (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func rawString(m map[string]json.RawMessage, key string) string {
	var s string
	if raw, ok := m[key]; ok {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

// merge returns parent with child's keys applied on top (DynamicConfig::apply).
func merge(parent, child map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(parent)+len(child))
	for k, v := range parent {
		out[k] = v
	}
	for k, v := range child {
		out[k] = v
	}
	return out
}

// loadVendor follows PresetBundle::load_vendor_configs_from_json: read the
// vendor index, then each list in order (processes, filaments, machines),
// resolving "inherits" against the presets of the same type already loaded
// from this vendor, falling back to the Orca filament library (base_bundle).
// It returns the resolved filament configs, which is what the Orca library
// exposes to other vendors as m_config_maps.
func (c *Catalog) loadVendor(sysDir, vendor string, base map[string]map[string]json.RawMessage) (map[string]map[string]json.RawMessage, error) {
	b, err := os.ReadFile(filepath.Join(sysDir, vendor+".json"))
	if err != nil {
		return nil, err
	}
	var idx vendorIndex
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, fmt.Errorf("vendor index %s: %w", vendor, err)
	}
	dir := filepath.Join(sysDir, vendor)

	// Printer models and their variants (nozzle diameters), used to drop
	// machine presets whose printer_model/printer_variant the vendor does not
	// define.
	models := map[string][]string{}
	for _, sf := range idx.MachineModels {
		m, err := readJSONMap(filepath.Join(dir, sf.SubPath))
		if err != nil {
			c.Problems = append(c.Problems, fmt.Sprintf("%s: machine model %q: %v", vendor, sf.Name, err))
			continue
		}
		models[sf.Name] = strings.Split(rawString(m, "nozzle_diameter"), ";")
	}

	var filaments map[string]map[string]json.RawMessage
	for _, list := range []struct {
		kind  domain.PresetKind
		files []subfile
	}{{domain.KindProcess, idx.Processes}, {domain.KindFilament, idx.Filaments}, {domain.KindMachine, idx.Machines}} {
		configs := map[string]map[string]json.RawMessage{}
		for _, sf := range list.files {
			if err := c.loadSystemPreset(dir, vendor, list.kind, sf, configs, base, models); err != nil {
				c.Problems = append(c.Problems, fmt.Sprintf("%s: %s %q: %v", vendor, list.kind, sf.Name, err))
			}
		}
		if list.kind == domain.KindFilament {
			filaments = configs
		}
	}
	return filaments, nil
}

func (c *Catalog) loadSystemPreset(dir, vendor string, kind domain.PresetKind, sf subfile,
	configs, base map[string]map[string]json.RawMessage, models map[string][]string) error {
	file := filepath.Join(dir, sf.SubPath)
	own, err := readJSONMap(file)
	if err != nil {
		return err
	}
	name := rawString(own, keyName)
	if name == "" {
		name = sf.Name
	}
	inherits := rawString(own, keyInherits)
	var cfg map[string]json.RawMessage
	if inherits != "" {
		parent, ok := configs[inherits]
		if !ok && base != nil {
			parent, ok = base[inherits]
		}
		if !ok {
			return fmt.Errorf("can not find inherits %q", inherits)
		}
		cfg = merge(parent, own)
	} else {
		cfg = merge(nil, own)
	}
	if rawString(own, keyInstantiation) == "false" {
		// Abstract base preset: only kept for inheritance.
		configs[name] = cfg
		return nil
	}
	if kind == domain.KindMachine {
		model, variant := rawString(cfg, "printer_model"), rawString(cfg, "printer_variant")
		variants, ok := models[model]
		if model == "" || variant == "" || !ok || !slices.Contains(variants, variant) {
			return fmt.Errorf("printer_model %q / printer_variant %q not defined by the vendor; ignored", model, variant)
		}
	}
	if _, dup := c.presets[kind][name]; dup {
		return errors.New("already loaded from another bundle")
	}
	configs[name] = cfg
	c.presets[kind][name] = &Preset{
		Name: name, Kind: kind, Vendor: vendor, System: true,
		Inherits: inherits, SystemName: name, File: file, Config: cfg,
	}
	return nil
}

// updateLibraryExcludedFrom is PresetCollection::update_library_profile_excluded_from:
// an Orca-library filament with no compatible_printers is hidden for every
// printer that a vendor filament with the same alias lists.
func (c *Catalog) updateLibraryExcludedFrom() {
	byAlias := map[string][]*Preset{}
	for _, p := range c.presets[domain.KindFilament] {
		if p.Vendor == orcaFilamentLibrary && len(p.Strings("compatible_printers")) == 0 {
			byAlias[p.alias()] = append(byAlias[p.alias()], p)
		}
	}
	for _, p := range c.presets[domain.KindFilament] {
		if p.Vendor == "" || p.Vendor == orcaFilamentLibrary {
			continue
		}
		printers := p.Strings("compatible_printers")
		if len(printers) == 0 {
			continue
		}
		for _, lib := range byAlias[p.alias()] {
			ex := c.excludedFrom[lib.Name]
			if ex == nil {
				ex = map[string]bool{}
				c.excludedFrom[lib.Name] = ex
			}
			for _, pr := range printers {
				ex[pr] = true
			}
		}
	}
}

// loadUser follows PresetCollection::load_presets for user presets:
// <dir>/<type>/base/*.json first, then <type>/*.json. The preset name is the
// file name, a file without a "version" is skipped, and a preset whose name
// is already taken by a system preset is not loaded.
func (c *Catalog) loadUser(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, kind := range []domain.PresetKind{domain.KindProcess, domain.KindFilament, domain.KindMachine} {
		type userFile struct {
			name string
			file string
			own  map[string]json.RawMessage
		}
		pending := map[string]*userFile{}
		var order []string
		for _, sub := range []string{filepath.Join(string(kind), "base"), string(kind)} {
			entries, err := os.ReadDir(filepath.Join(dir, sub))
			if err != nil {
				continue
			}
			for _, e := range entries {
				stem, ok := strings.CutSuffix(e.Name(), ".json")
				if !ok || e.IsDir() {
					continue
				}
				file := filepath.Join(dir, sub, e.Name())
				if _, taken := c.presets[kind][stem]; taken {
					continue
				}
				if _, taken := pending[stem]; taken {
					continue
				}
				own, err := readJSONMap(file)
				if err != nil {
					c.Problems = append(c.Problems, fmt.Sprintf("user %s %q: %v", kind, stem, err))
					continue
				}
				if rawString(own, keyVersion) == "" {
					continue
				}
				pending[stem] = &userFile{name: stem, file: file, own: own}
				order = append(order, stem)
			}
		}
		// Resolve parents first (base/ before the rest, then by dependency).
		// Presets with instantiation "false" are loaded but hidden
		// (Preset::is_visible): usable as parents, not selectable.
		done := map[string]*Preset{}
		var resolve func(name string, depth int) (*Preset, error)
		resolve = func(name string, depth int) (*Preset, error) {
			if p, ok := c.presets[kind][name]; ok {
				return p, nil
			}
			if p, ok := done[name]; ok {
				return p, nil
			}
			uf, ok := pending[name]
			if !ok {
				return nil, fmt.Errorf("can not find parent %q", name)
			}
			if depth > 32 {
				return nil, fmt.Errorf("inherits loop at %q", name)
			}
			p := &Preset{Name: name, Kind: kind, File: uf.file, Inherits: rawString(uf.own, keyInherits)}
			if p.Inherits != "" {
				parent, err := resolve(p.Inherits, depth+1)
				if err != nil {
					return nil, err
				}
				p.Config = merge(parent.Config, uf.own)
				p.SystemName = parent.SystemName
			} else {
				p.Config = merge(nil, uf.own)
			}
			delete(pending, name)
			done[name] = p
			if rawString(uf.own, keyInstantiation) != "false" {
				c.presets[kind][name] = p
			}
			return p, nil
		}
		for _, name := range order {
			if _, ok := pending[name]; !ok {
				continue
			}
			if _, err := resolve(name, 0); err != nil {
				c.Problems = append(c.Problems, fmt.Sprintf("user %s %q: %v", kind, name, err))
				delete(pending, name)
			}
		}
	}
	return nil
}

// Get returns a selectable preset by name.
func (c *Catalog) Get(kind domain.PresetKind, name string) (*Preset, error) {
	if p, ok := c.presets[kind][name]; ok {
		return p, nil
	}
	return nil, domain.Invalidf("no %s preset named %q", kind, name)
}

// CompatibleWithPrinter is is_compatible_with_printer (Preset.cpp) for a
// process or filament preset:
//   - an Orca-library filament excluded for the printer (or its parent) is not
//     compatible;
//   - with no compatible_printers, a non-empty compatible_printers_condition
//     decides (not evaluated here: reported as compatible);
//   - otherwise it is compatible when compatible_printers is empty, lists the
//     printer, or, for a user printer, lists the printer's parent.
func (c *Catalog) CompatibleWithPrinter(p, printer *Preset) bool {
	if p.Kind == domain.KindFilament && p.Vendor == orcaFilamentLibrary {
		ex := c.excludedFrom[p.Name]
		if ex[printer.Name] || ex[printer.Inherits] {
			return false
		}
	}
	printers := p.Strings("compatible_printers")
	if len(printers) == 0 {
		return true
	}
	if slices.Contains(printers, printer.Name) {
		return true
	}
	return !printer.System && printer.Inherits != "" && slices.Contains(printers, printer.Inherits)
}

// List returns the presets of a kind that are compatible with the printer,
// sorted by name. For machines it returns the presets of the same printer
// model (the nozzle variants and user presets based on them).
func (c *Catalog) List(kind domain.PresetKind, printerName string) ([]domain.PresetInfo, error) {
	printer, err := c.Get(domain.KindMachine, printerName)
	if err != nil {
		return nil, err
	}
	var out []domain.PresetInfo
	for _, p := range c.presets[kind] {
		switch kind {
		case domain.KindMachine:
			if p.String("printer_model") != printer.String("printer_model") {
				continue
			}
		default:
			if !c.CompatibleWithPrinter(p, printer) {
				continue
			}
		}
		pi := p.info()
		if kind != domain.KindMachine && len(p.Strings("compatible_printers")) == 0 {
			pi.Condition = p.String("compatible_printers_condition")
		}
		out = append(out, pi)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
