# internal/infra/elegooslicer

Slices models for the Elegoo Centauri Carbon 2 with the installed ElegooSlicer
CLI (`elegoo-slicer`, 1.5.3.5, an OrcaSlicer 2.4.2 fork). It only slices and
never talks to the printer.

```go
s := elegooslicer.New(elegooslicer.Options{})
res, err := s.Slice(ctx, domain.SliceRequest{
    Models:    []string{"part.stl"},
    Filaments: []string{"Elegoo PLA+ @ECC2"}, // one per tool
})
// res.GCodePath, res.ThreeMFPath, res.EstimatedTime, res.TotalFilamentG, res.Layers, res.Warnings
list, err := s.ListPresets(ctx, domain.KindFilament, "") // "" = the CC2 0.4 nozzle
```

The ElegooSlicer source is the reference for everything here. File and function
names below refer to
[elegooofficial/ElegooSlicer](https://github.com/elegooofficial/ElegooSlicer).

## Presets

The CLI does not look presets up by name. `--load-settings`/`--load-filaments`
take JSON files and load them as they are (`load_config_file` in
`src/ElegooSlicer.cpp` → `DynamicPrintConfig::load_from_json`), with no
`inherits` resolution. So we resolve the presets ourselves, the way the GUI
builds them, and write each one as a single complete file.

- **System presets** (`presets.go`, `loadVendor`), following
  `PresetBundle::load_vendor_configs_from_json` in
  `src/libslic3r/PresetBundle.cpp`. The `OrcaFilamentLibrary` bundle is loaded
  first (`load_system_presets_from_json`), then each `system/<vendor>.json`.
  Each list is read in index order (processes, then filaments, then machines).
  A preset is its parent's resolved config with its own keys applied on top.
  The parent comes from the same vendor and type, and filaments fall back to
  the Orca library (`base_bundle`). `instantiation: "false"` presets are only
  parents. Machine presets whose `printer_model`/`printer_variant` the vendor
  doesn't define are dropped.
- **User presets** (`loadUser`), following `PresetCollection::load_presets` in
  `Preset.cpp`. These live in `user/<user>/{process,filament,machine}`, with
  `base/` loaded first. The name comes from the file name, files without a
  `version` are skipped, and the preset is applied over its parent.
- **Reloading.** `Slicer.Catalog` loads the presets on first use and keeps
  them. On each call it stats the `.json` files in the user directories above
  (name, size, modification time; nothing is parsed) and loads the catalog
  again when that list changed, so a preset saved in the GUI while the server
  runs is seen by the next `list_presets` or `slice`. System presets are only
  re-read by a restart (or `Slicer.Reload`).
- **Written for the CLI** (`Preset.fileJSON`). A system preset is written with
  `from: "system"` and no `inherits`, the same form as the flattened
  `machine_full`/`process_full` profiles that the CLI itself loads. With
  `from: "system"` the CLI uses the preset's own name as its system name. It
  then sets `printer_settings_id`/`print_settings_id`/`filament_settings_id`
  from the names and passes its compatibility check (the "upwards check":
  the process's `compatible_printers` must contain the machine's system
  name). A user preset is written with `from: "User"` and `inherits` set to
  its system ancestor. We don't need to rewrite `inherits` or
  `compatible_printers`.
- Keys that no preset in the chain sets fall back to the built-in defaults
  (`PrintConfig.cpp`). The CLI applies those itself.
- **Compatibility** (`Catalog.CompatibleWithPrinter`) is
  `is_compatible_with_printer` in `Preset.cpp`. A preset is compatible when its
  `compatible_printers` list is empty or contains the printer, or, for a user
  printer, contains the printer's parent. Orca-library filaments are excluded
  for printers that a vendor filament with the same alias lists
  (`update_library_profile_excluded_from`). We don't evaluate
  `compatible_printers_condition`; no Elegoo or Orca-library profile sets one.
  The GUI's "installed filaments" visibility filter isn't applied.

## Bed type

The plate isn't a preset setting. The GUI keeps it per printer in its app
config and falls back to `Preset::get_default_bed_type` (`Preset.cpp`): the
machine's `default_bed_type` as a `BedType` enum number. The CC2 sets `"4"`,
which is `btPTE` = **"Textured PEI Plate"** (`s_keys_map_BedType`,
`PrintConfig.cpp`). The CLI's own default is `btPC` "Cool Plate", which is why
PLA came out with a 35 °C bed. We pass `--curr-bed-type "<plate>"` (command-line
settings override all loaded files, `m_print_config.apply(m_extra_config)`),
which defaults to the printer's `default_bed_type`. The filament's bed
temperature key for each plate is `get_bed_temp_key` (`PrintConfig.hpp`); for
the textured plate it is `textured_plate_temp` (60 °C for Elegoo PLA+). A
filament with 0 for the chosen plate is rejected, as `Print::validate` does.

## Brim

The project rule is no brim, so `Request.Brim` defaults to `no_brim`. No CC2
process profile sets `brim_type`, so without a value the slicer falls back to
its built-in default, `btAutoBrim` (`PrintConfig.cpp`). That default is what
put a brim on the first hole-jig print. The valid values are the keys of
`s_keys_map_BrimType`: `no_brim`, `auto_brim`, `brim_ears`, `painted`,
`outer_only`, `inner_only`, `outer_and_inner`. The value is passed as
`--brim-type`, like the bed type. Set `Brim` (for example `outer_only`) for
parts with a small footprint. `Result.Brim` reports the value used.

## Running the CLI

```
elegoo-slicer --datadir <tmp>/data --logfile <tmp>/slicer.log
  --load-settings "<tmp>/machine.json;<tmp>/process.json"
  --load-filaments "<tmp>/filament_1.json;..." --curr-bed-type "Textured PEI Plate" --brim-type no_brim
  [--load-filament-ids 1,2] [--arrange 0|1] [--orient 0|1] [--<setting-key>=<value> ...]
  --slice 0 --outputdir OUT --export-3mf NAME.gcode.3mf MODEL...
```

- `--datadir` and the working directory point at a private temp dir, so the
  CLI never writes into the GUI's `~/.config/ElegooSlicer`. Without
  `--logfile`, the CLI also drops a `00000.log` in its working directory.
- **3MF export:** `--export-3mf` takes a bare file name. The CLI prepends the
  output directory (`export_3mf_file = outfile_dir + "/" + export_3mf_file` in
  `CLI::run`), so passing an absolute path gave `OUT//abs/path`, which failed
  with `CLI_EXPORT_3MF_ERROR` (-13). A bare file name produces the
  `.gcode.3mf` with the G-code embedded, like the GUI's.
- Overrides use the CLI's own mechanism: every config key is a CLI option
  (`DynamicConfig::read_cli`, `key_name` → `--key-name`), and these values
  take priority over the loaded presets.
- Results come from `OUT/result.json` (`record_exit_reson`: `return_code`, which
  holds the `CLI_*` codes from `libslic3r/Utils.hpp`, and `error_string`), from
  the G-code statistics and `CONFIG_BLOCK` (`gcode.go`), and from the slicing
  warnings in the log.
- **Changed settings in the 3MF** (`diffsettings.go`): the CLI writes
  `different_settings_to_system` in `Metadata/project_settings.config` as
  empty entries. The array is `[process, filament 1..n, printer]`, each entry
  a `;`-separated key list. The GUI does not read the 3MF's values as they
  are. For each section, `PresetBundle::load_config_file_config` passes the
  entry (plus `inherits`/`*_settings_id`) to
  `PresetCollection::load_external_preset` (`Preset.cpp`). When that slot of
  `inherits_group` names a parent, it rebuilds the config from that parent and
  keeps the 3MF's value only for the listed keys
  (`update_non_diff_values_to_base_config`, `PrintConfig.cpp`). For a system
  preset with an empty `inherits_group` slot, it does the same against the
  named preset. The CLI fills `inherits_group` with a user preset's system
  ancestor, so with empty entries the GUI drops the overrides, the brim and
  all of a user preset's own values (a 100%-infill, 13-wall user process came
  back as the system 15%, 2 walls). It then selects the named preset, marked
  modified if the rebuilt values differ from it.
- So, after the export, we record what the GUI itself writes
  (`PresetBundle::full_fff_config`): every key whose exported value differs
  from the preset's **system base** (`Catalog.systemBase`: the system preset
  itself, or a user preset's system ancestor, the same name the CLI puts in
  `inherits_group`). Values are compared semantically, so `"1"` = `"1.0"`
  and a one-element array equals its element. A key the system base doesn't
  set has the built-in default there, which we can't compare. It is recorded
  when the named preset sets it, or when it is one we set (`Overrides`,
  `brim_type`), since listing it only keeps the sliced value. The section
  comes from which kind of preset sets the key (`brim_type` is process). The
  keys the CLI already wrote are kept. `thumbnails` and `best_object_pos` are
  skipped because the CLI writes them in another format. A set key that no
  preset knows is not recorded and gets a warning. Only that one JSON entry
  is rewritten, in place; every other zip entry, the G-code and its md5
  included, is copied unchanged. The `curr_bed_type` setting is not recorded:
  it is not a key in any preset, and the plate is the printer's default.
- **No thumbnails:** the CLI asks GLFW for an OpenGL 3.4 context, which doesn't
  exist ("Invalid OpenGL version 3.4"). It then skips thumbnails, so the
  G-code and 3MF have no preview image. `Result.Warnings` reports this.

## Tests

`go test ./...` runs the unit tests on a fixture data directory. The real
slice is opt-in:

```
ELEGOO_SLICER_TEST=1 go test ./internal/infra/elegooslicer -run Integration -v
```
