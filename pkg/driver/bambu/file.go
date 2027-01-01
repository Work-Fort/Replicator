package bambu

import (
	"archive/zip"
	"io"
	"os"
	"strings"

	"github.com/Work-Fort/Replicator/pkg/driver"
)

// containerEnding is the ending of a sliced 3MF file, the only kind that the printer
// starts a print from, and plateFile the G-code in it.
const (
	containerEnding = ".gcode.3mf"
	plateFile       = "Metadata/plate_1.gcode"
)

// checkPrintName fails unless name is that of a print file, without a path.
func checkPrintName(name string) error {
	if err := driver.CheckFilename(name); err != nil {
		return err
	}
	base, ok := strings.CutSuffix(name, containerEnding)
	if !ok {
		base, ok = strings.CutSuffix(name, ".gcode")
	}
	if !ok || base == "" || strings.Contains(name, "..") {
		return driver.Invalid("not the name of a .gcode or %s file", containerEnding)
	}
	return nil
}

// printerName is the name on the printer of the file that the bridge calls name.
func printerName(name string) string {
	if strings.HasSuffix(name, containerEnding) {
		return name
	}
	return name + ".3mf"
}

// The least that makes a 3MF file. It has no model, only the G-code.
var containerParts = []struct{ name, text string }{
	{"[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="model" ContentType="application/vnd.ms-package.3dmanufacturing-3dmodel+xml"/><Default Extension="gcode" ContentType="text/x.gcode"/></Types>`},
	{"_rels/.rels", `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Target="/3D/3dmodel.model" Id="rel-1" Type="http://schemas.microsoft.com/3dmanufacturing/2013/01/3dmodel"/></Relationships>`},
	{"3D/3dmodel.model", `<?xml version="1.0" encoding="UTF-8"?>
<model unit="millimeter" xml:lang="en-US" xmlns="http://schemas.microsoft.com/3dmanufacturing/core/2015/02"><resources/><build/></model>`},
}

// packed returns the file to send for f, which has size bytes and is called name: f
// itself if it is a sliced 3MF file, or a new one around the G-code. Either is at its
// start. remove removes a new one.
func packed(f *os.File, size int64, name string) (_ *os.File, remove func(), err error) {
	if strings.HasSuffix(name, containerEnding) {
		z, err := zip.NewReader(f, size)
		if err != nil {
			return nil, nil, driver.Invalid("the file is not a 3MF file")
		}
		if _, err := z.Open(plateFile); err != nil {
			return nil, nil, driver.Invalid("the 3MF file has no G-code for its first plate")
		}
		_, err = f.Seek(0, io.SeekStart)
		return f, func() {}, err
	}
	out, err := os.CreateTemp("", "replicator-upload-*.3mf")
	if err != nil {
		return nil, nil, err
	}
	remove = func() {
		_ = out.Close()
		_ = os.Remove(out.Name())
	}
	defer func() {
		if err != nil {
			remove()
		}
	}()
	z := zip.NewWriter(out)
	for _, p := range containerParts {
		w, err := z.Create(p.name)
		if err != nil {
			return nil, nil, err
		}
		if _, err := io.WriteString(w, p.text); err != nil {
			return nil, nil, err
		}
	}
	w, err := z.Create(plateFile)
	if err != nil {
		return nil, nil, err
	}
	if _, err = io.Copy(w, f); err != nil {
		return nil, nil, err
	}
	if err = z.Close(); err != nil {
		return nil, nil, err
	}
	_, err = out.Seek(0, io.SeekStart)
	return out, remove, err
}
