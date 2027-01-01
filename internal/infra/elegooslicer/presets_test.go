package elegooslicer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// fixture is a miniature ElegooSlicer data directory: an Orca filament
// library, one vendor ("Acme") and some user presets.
var fixture = map[string]string{
	"system/OrcaFilamentLibrary.json": `{"name":"OrcaFilamentLibrary","filament_list":[
		{"name":"fdm_filament_common","sub_path":"filament/fdm_filament_common.json"},
		{"name":"Lib PLA @base","sub_path":"filament/Lib PLA @base.json"},
		{"name":"Generic PLA @System","sub_path":"filament/Generic PLA @System.json"},
		{"name":"Acme PLA @System","sub_path":"filament/Acme PLA @System.json"}]}`,
	"system/OrcaFilamentLibrary/filament/fdm_filament_common.json": `{"type":"filament","name":"fdm_filament_common","from":"system","instantiation":"false",
		"filament_type":["PLA"],"nozzle_temperature":["200"],"textured_plate_temp":["55"],"compatible_printers":[]}`,
	"system/OrcaFilamentLibrary/filament/Lib PLA @base.json": `{"type":"filament","name":"Lib PLA @base","inherits":"fdm_filament_common","from":"system","instantiation":"false",
		"filament_id":"LIB01","nozzle_temperature":["210"]}`,
	"system/OrcaFilamentLibrary/filament/Generic PLA @System.json": `{"type":"filament","name":"Generic PLA @System","inherits":"Lib PLA @base","from":"system","instantiation":"true"}`,
	"system/OrcaFilamentLibrary/filament/Acme PLA @System.json":    `{"type":"filament","name":"Acme PLA @System","inherits":"Lib PLA @base","from":"system","instantiation":"true"}`,

	"system/Acme.json": `{"name":"Acme",
		"machine_model_list":[{"name":"Acme X1","sub_path":"machine/Acme X1.json"}],
		"process_list":[
			{"name":"fdm_process_common","sub_path":"process/fdm_process_common.json"},
			{"name":"0.20mm Standard @X1","sub_path":"process/0.20mm Standard @X1.json"},
			{"name":"0.12mm Fine @X1","sub_path":"process/0.12mm Fine @X1.json"},
			{"name":"0.20mm @Other","sub_path":"process/0.20mm @Other.json"}],
		"filament_list":[
			{"name":"Acme PLA @X1","sub_path":"filament/Acme PLA @X1.json"},
			{"name":"Acme PETG @base","sub_path":"filament/Acme PETG @base.json"},
			{"name":"Acme PETG @X1","sub_path":"filament/Acme PETG @X1.json"},
			{"name":"Acme Cold @X1","sub_path":"filament/Acme Cold @X1.json"},
			{"name":"Orphan @X1","sub_path":"filament/Orphan @X1.json"}],
		"machine_list":[
			{"name":"fdm_machine_common","sub_path":"machine/fdm_machine_common.json"},
			{"name":"Acme X1 0.4 nozzle","sub_path":"machine/Acme X1 0.4 nozzle.json"},
			{"name":"Acme X1 0.8 nozzle","sub_path":"machine/Acme X1 0.8 nozzle.json"}]}`,
	"system/Acme/machine/Acme X1.json": `{"type":"machine_model","name":"Acme X1","nozzle_diameter":"0.4;0.6"}`,
	"system/Acme/machine/fdm_machine_common.json": `{"type":"machine","name":"fdm_machine_common","from":"system","instantiation":"false",
		"printable_height":"200","nozzle_diameter":["0.4"],"printer_variant":"0.4"}`,
	"system/Acme/machine/Acme X1 0.4 nozzle.json": `{"type":"machine","name":"Acme X1 0.4 nozzle","inherits":"fdm_machine_common","from":"system","instantiation":"true",
		"printer_model":"Acme X1","printable_height":"256","default_bed_type":"4",
		"default_print_profile":"0.20mm Standard @X1","default_filament_profile":["Acme PLA @X1"]}`,
	"system/Acme/machine/Acme X1 0.8 nozzle.json": `{"type":"machine","name":"Acme X1 0.8 nozzle","inherits":"Acme X1 0.4 nozzle","from":"system","instantiation":"true",
		"printer_variant":"0.8","nozzle_diameter":["0.8"]}`,
	"system/Acme/process/fdm_process_common.json": `{"type":"process","name":"fdm_process_common","from":"system","instantiation":"false",
		"layer_height":"0.2","wall_loops":"2","sparse_infill_density":"15%"}`,
	"system/Acme/process/0.20mm Standard @X1.json": `{"type":"process","name":"0.20mm Standard @X1","inherits":"fdm_process_common","from":"system","instantiation":"true",
		"wall_loops":"3","compatible_printers":["Acme X1 0.4 nozzle"]}`,
	"system/Acme/process/0.12mm Fine @X1.json": `{"type":"process","name":"0.12mm Fine @X1","inherits":"0.20mm Standard @X1","from":"system","instantiation":"true",
		"layer_height":"0.12"}`,
	"system/Acme/process/0.20mm @Other.json": `{"type":"process","name":"0.20mm @Other","inherits":"fdm_process_common","from":"system","instantiation":"true",
		"compatible_printers":["Other printer"]}`,
	"system/Acme/filament/Acme PLA @X1.json": `{"type":"filament","name":"Acme PLA @X1","inherits":"Lib PLA @base","from":"system","instantiation":"true",
		"textured_plate_temp":["60"],"compatible_printers":["Acme X1 0.4 nozzle"]}`,
	"system/Acme/filament/Acme PETG @base.json": `{"type":"filament","name":"Acme PETG @base","from":"system","instantiation":"false",
		"filament_type":["PETG"],"filament_id":"ACME02","textured_plate_temp":["70"]}`,
	"system/Acme/filament/Acme PETG @X1.json": `{"type":"filament","name":"Acme PETG @X1","inherits":"Acme PETG @base","from":"system","instantiation":"true",
		"compatible_printers":["Acme X1 0.4 nozzle"]}`,
	"system/Acme/filament/Acme Cold @X1.json": `{"type":"filament","name":"Acme Cold @X1","inherits":"Acme PETG @base","from":"system","instantiation":"true",
		"textured_plate_temp":["0"],"compatible_printers":["Acme X1 0.4 nozzle"]}`,
	"system/Acme/filament/Orphan @X1.json": `{"type":"filament","name":"Orphan @X1","inherits":"Nowhere @base","from":"system","instantiation":"true"}`,

	"user/default/machine/My X1.json": `{"type":"machine","name":"My X1","inherits":"Acme X1 0.4 nozzle","from":"User","version":"1.5.3.5",
		"printable_height":"250"}`,
	"user/default/process/My Standard.json": `{"type":"process","name":"ignored, the file name counts","inherits":"0.20mm Standard @X1","from":"User","version":"1.5.3.5",
		"sparse_infill_density":"40%"}`,
	"user/default/process/No Version.json":    `{"type":"process","inherits":"0.20mm Standard @X1","from":"User"}`,
	"user/default/filament/base/My Base.json": `{"type":"filament","from":"User","version":"1.5.3.5","instantiation":"false","filament_type":["PLA"]}`,
	"user/default/filament/My PLA.json":       `{"type":"filament","inherits":"My Base","from":"User","version":"1.5.3.5","compatible_printers":["Acme X1 0.4 nozzle"]}`,
	"user/default/filament/My PETG.json": `{"type":"filament","inherits":"Acme PETG @X1","from":"User","version":"1.5.3.5",
		"textured_plate_temp":["75"],"filament_extruder_variant":["Direct Drive Standard"]}`,
}

func writeFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range fixture {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func loadFixture(t *testing.T) *Catalog {
	t.Helper()
	c, err := LoadCatalog(CatalogOptions{DataDir: writeFixture(t)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustGet(t *testing.T, c *Catalog, kind domain.PresetKind, name string) *Preset {
	t.Helper()
	p, err := c.Get(kind, name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInheritanceChain(t *testing.T) {
	c := loadFixture(t)

	fine := mustGet(t, c, domain.KindProcess, "0.12mm Fine @X1")
	for key, want := range map[string]string{
		"layer_height":          "0.12", // own
		"wall_loops":            "3",    // parent
		"sparse_infill_density": "15%",  // grandparent (abstract)
	} {
		if got := fine.String(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if got := fine.Strings("compatible_printers"); !slices.Equal(got, []string{"Acme X1 0.4 nozzle"}) {
		t.Errorf("inherited compatible_printers = %q", got)
	}

	// A vendor filament inheriting from the Orca filament library.
	pla := mustGet(t, c, domain.KindFilament, "Acme PLA @X1")
	if got := pla.String("filament_id"); got != "LIB01" {
		t.Errorf("filament_id = %q, want LIB01 from the library base", got)
	}
	if got := pla.Strings("nozzle_temperature"); !slices.Equal(got, []string{"210"}) {
		t.Errorf("nozzle_temperature = %q", got)
	}
	if got := pla.Strings("textured_plate_temp"); !slices.Equal(got, []string{"60"}) {
		t.Errorf("textured_plate_temp = %q", got)
	}

	m := mustGet(t, c, domain.KindMachine, "Acme X1 0.4 nozzle")
	if m.String("printable_height") != "256" || m.String("printer_variant") != "0.4" {
		t.Errorf("machine not merged: %q %q", m.String("printable_height"), m.String("printer_variant"))
	}
	if m.SystemName != m.Name || !m.System || m.Vendor != "Acme" {
		t.Errorf("machine metadata: %+v", m)
	}
}

func TestAbstractAndInvalidPresets(t *testing.T) {
	c := loadFixture(t)
	for _, n := range []struct {
		kind domain.PresetKind
		name string
	}{
		{domain.KindProcess, "fdm_process_common"},
		{domain.KindFilament, "Lib PLA @base"},
		{domain.KindFilament, "Orphan @X1"},        // parent missing
		{domain.KindMachine, "Acme X1 0.8 nozzle"}, // variant not in the model
		{domain.KindProcess, "No Version"},         // user file without version
		{domain.KindFilament, "My Base"},           // user abstract base
	} {
		if _, err := c.Get(n.kind, n.name); err == nil {
			t.Errorf("%s %q should not be selectable", n.kind, n.name)
		}
	}
	joined := strings.Join(c.Problems, "\n")
	for _, want := range []string{`"Orphan @X1": can not find inherits "Nowhere @base"`, `"Acme X1 0.8 nozzle"`} {
		if !strings.Contains(joined, want) {
			t.Errorf("Problems missing %q:\n%s", want, joined)
		}
	}
}

func TestUserPresets(t *testing.T) {
	c := loadFixture(t)
	p := mustGet(t, c, domain.KindProcess, "My Standard")
	if p.System || p.SystemName != "0.20mm Standard @X1" {
		t.Errorf("user process: system=%v systemName=%q", p.System, p.SystemName)
	}
	if p.String("sparse_infill_density") != "40%" || p.String("wall_loops") != "3" {
		t.Errorf("user process not merged over its parent")
	}
	m := mustGet(t, c, domain.KindMachine, "My X1")
	if m.SystemName != "Acme X1 0.4 nozzle" || m.String("printable_height") != "250" {
		t.Errorf("user machine: %q %q", m.SystemName, m.String("printable_height"))
	}
	f := mustGet(t, c, domain.KindFilament, "My PLA") // inherits a user base
	if !slices.Equal(f.Strings("filament_type"), []string{"PLA"}) {
		t.Errorf("user filament base not applied")
	}
}

func names(l []domain.PresetInfo) []string {
	var out []string
	for _, p := range l {
		out = append(out, p.Name)
	}
	return out
}

func TestList(t *testing.T) {
	c := loadFixture(t)

	procs, err := c.List(domain.KindProcess, "Acme X1 0.4 nozzle")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(procs), []string{"0.12mm Fine @X1", "0.20mm Standard @X1", "My Standard"}; !slices.Equal(got, want) {
		t.Errorf("processes = %q, want %q", got, want)
	}

	fils, err := c.List(domain.KindFilament, "Acme X1 0.4 nozzle")
	if err != nil {
		t.Fatal(err)
	}
	// "Acme PLA @System" is an Orca-library filament with no
	// compatible_printers, but the vendor's "Acme PLA @X1" has the same alias
	// and lists this printer, so the library one is excluded for it.
	want := []string{"Acme Cold @X1", "Acme PETG @X1", "Acme PLA @X1", "Generic PLA @System", "My PETG", "My PLA"}
	if got := names(fils); !slices.Equal(got, want) {
		t.Errorf("filaments = %q, want %q", got, want)
	}

	// A user printer is compatible with what its parent is compatible with.
	procs, err = c.List(domain.KindProcess, "My X1")
	if err != nil {
		t.Fatal(err)
	}
	if got := names(procs); !slices.Contains(got, "0.20mm Standard @X1") || slices.Contains(got, "0.20mm @Other") {
		t.Errorf("processes for user printer = %q", got)
	}

	machines, err := c.List(domain.KindMachine, "Acme X1 0.4 nozzle")
	if err != nil {
		t.Fatal(err)
	}
	if got := names(machines); !slices.Equal(got, []string{"Acme X1 0.4 nozzle", "My X1"}) {
		t.Errorf("machines = %q", got)
	}
}

func TestFileJSON(t *testing.T) {
	c := loadFixture(t)
	decode := func(p *Preset) map[string]any {
		b, err := p.fileJSON()
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	sys := decode(mustGet(t, c, domain.KindProcess, "0.12mm Fine @X1"))
	if sys["from"] != "system" || sys["name"] != "0.12mm Fine @X1" || sys["type"] != "process" || sys["instantiation"] != "true" {
		t.Errorf("system file metadata: %v %v %v %v", sys["from"], sys["name"], sys["type"], sys["instantiation"])
	}
	if _, ok := sys["inherits"]; ok {
		t.Error("system preset file keeps inherits")
	}
	if sys["sparse_infill_density"] != "15%" {
		t.Error("system preset file is not flattened")
	}
	user := decode(mustGet(t, c, domain.KindMachine, "My X1"))
	if user["from"] != "User" || user["inherits"] != "Acme X1 0.4 nozzle" || user["name"] != "My X1" {
		t.Errorf("user file metadata: %v %v %v", user["from"], user["inherits"], user["name"])
	}
}

func TestBedType(t *testing.T) {
	c := loadFixture(t)
	if got := DefaultBedType(mustGet(t, c, domain.KindMachine, "Acme X1 0.4 nozzle")); got != domain.BedTexturedPEIPlate {
		t.Errorf("default bed type = %q, want Textured PEI Plate", got)
	}
	p := &Preset{Config: map[string]json.RawMessage{}}
	if got := DefaultBedType(p); got != domain.BedHighTempPlate {
		t.Errorf("no default_bed_type -> %q, want High Temp Plate", got)
	}
	for in, want := range map[string]domain.BedType{
		"textured pei plate":                 domain.BedTexturedPEIPlate,
		"Smooth PEI Plate / High Temp Plate": domain.BedHighTempPlate,
		"Smooth Cool Plate":                  domain.BedCoolPlate,
		"4":                                  domain.BedTexturedPEIPlate,
	} {
		if got, err := domain.ParseBedType(in); err != nil || got != want {
			t.Errorf("ParseBedType(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := domain.ParseBedType("glass"); err == nil {
		t.Error("ParseBedType accepted glass")
	}
	if BedTempKey(domain.BedTexturedPEIPlate) != "textured_plate_temp" || BedTempKey(domain.BedHighTempPlate) != "hot_plate_temp" {
		t.Error("BedTempKey mapping")
	}
}

func TestResolveRequest(t *testing.T) {
	s := New(Options{Catalog: CatalogOptions{DataDir: writeFixture(t)}})

	req := domain.SliceRequest{Printer: "Acme X1 0.4 nozzle"}
	r, err := s.resolve(&req)
	if err != nil {
		t.Fatal(err)
	}
	if r.process.Name != "0.20mm Standard @X1" || len(r.filaments) != 1 || r.filaments[0].Name != "Acme PLA @X1" {
		t.Errorf("defaults: process %q filaments %v", r.process.Name, req.Filaments)
	}
	if r.bedType != domain.BedTexturedPEIPlate {
		t.Errorf("bed type = %q", r.bedType)
	}
	if r.brim != domain.BrimNone {
		t.Errorf("default brim = %q, want no_brim", r.brim)
	}
	req = domain.SliceRequest{Printer: "Acme X1 0.4 nozzle", Brim: "Outer_Only"}
	if r, err := s.resolve(&req); err != nil || r.brim != domain.BrimOuterOnly {
		t.Errorf("explicit brim: %v", err)
	}
	req = domain.SliceRequest{Printer: "Acme X1 0.4 nozzle", Brim: "mouse_ears"}
	if _, err := s.resolve(&req); err == nil {
		t.Error("unknown brim type accepted")
	}

	req = domain.SliceRequest{Printer: "Acme X1 0.4 nozzle", Process: "0.20mm @Other"}
	if _, err := s.resolve(&req); err == nil || !strings.Contains(err.Error(), "not compatible") {
		t.Errorf("incompatible process: err = %v", err)
	}

	req = domain.SliceRequest{Printer: "Acme X1 0.4 nozzle", Filaments: []string{"Acme PETG @X1", "Acme Cold @X1"}}
	if _, err := s.resolve(&req); err == nil || !strings.Contains(err.Error(), "filament 2") {
		t.Errorf("filament without a textured plate temperature: err = %v", err)
	}
	req = domain.SliceRequest{Printer: "Acme X1 0.4 nozzle", Filaments: []string{"Acme Cold @X1"}, BedType: "smooth cool plate"}
	if r, err := s.resolve(&req); err != nil || r.bedType != domain.BedCoolPlate {
		t.Errorf("explicit bed type: %v", err)
	}

	// A user printer counts as its system parent for the CLI's check.
	req = domain.SliceRequest{Printer: "My X1", Filaments: []string{"Generic PLA @System"}}
	if _, err := s.resolve(&req); err != nil {
		t.Errorf("user printer: %v", err)
	}
}

func TestCatalogSeesNewUserPresets(t *testing.T) {
	dir := writeFixture(t)
	s := New(Options{Binary: fakeBinary(t), Catalog: CatalogOptions{DataDir: dir}})
	first, err := s.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Get(domain.KindProcess, "My Strong"); err == nil {
		t.Fatal("My Strong exists before it was written")
	}
	if again, _ := s.Catalog(); again != first {
		t.Error("catalog reloaded although nothing changed")
	}

	// A preset saved while the server runs.
	path := filepath.Join(dir, "user/default/process/My Strong.json")
	body := `{"type":"process","inherits":"0.20mm Standard @X1","from":"User","version":"1.5.3.5","wall_loops":"5"}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := s.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, c, domain.KindProcess, "My Strong").String("wall_loops"); got != "5" {
		t.Errorf("new preset wall_loops = %q, want 5", got)
	}
	list, err := s.ListPresets(context.Background(), domain.KindProcess, "Acme X1 0.4 nozzle")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(list, func(p domain.PresetInfo) bool { return p.Name == "My Strong" }) {
		t.Errorf("ListPresets doesn't list the new preset: %v", list)
	}

	// Saved again with another value, then deleted.
	if err := os.WriteFile(path, []byte(strings.Replace(body, `"5"`, `"6"`, 1)+" "), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, err = s.Catalog(); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, c, domain.KindProcess, "My Strong").String("wall_loops"); got != "6" {
		t.Errorf("resaved preset wall_loops = %q, want 6", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if c, err = s.Catalog(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(domain.KindProcess, "My Strong"); err == nil {
		t.Error("deleted preset still in the catalog")
	}
}
