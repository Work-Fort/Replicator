package elegooslicer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// PrinterList reads ElegooSlicer's printer list (printer_list.json): the
// printers added in the GUI, with host, access code and serial number. It
// implements domain.PrinterDirectory. The file is read on every call, so a
// change made in the slicer is picked up.
type PrinterList struct {
	path string
}

// NewPrinterList returns the printer list at path, or at the default
// location (DefaultPrinterList) if path is empty.
func NewPrinterList(path string) *PrinterList { return &PrinterList{path: path} }

// DefaultPrinterList is where ElegooSlicer keeps its printer list on
// Linux: ~/.config/ElegooSlicer/user/printer_list.json.
func DefaultPrinterList() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "ElegooSlicer", "user", "printer_list.json"), nil
}

// printerEntry is one entry of printer_list.json, as ElegooSlicer writes it.
type printerEntry struct {
	Host         string `json:"host"`
	AccessCode   string `json:"accessCode"`
	SerialNumber string `json:"serialNumber"`
	PrinterName  string `json:"printerName"`
	PrinterModel string `json:"printerModel"`
}

func (e printerEntry) toDomain() domain.SlicerPrinter {
	return domain.SlicerPrinter(e)
}

// read reads the printer list. It returns the path it read.
func (l *PrinterList) read() (map[string]domain.SlicerPrinter, string, error) {
	path := l.path
	if path == "" {
		var err error
		if path, err = DefaultPrinterList(); err != nil {
			return nil, "", err
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, path, err
	}
	var entries map[string]printerEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, path, fmt.Errorf("replicator: parsing %s: %w", path, err)
	}
	list := make(map[string]domain.SlicerPrinter, len(entries))
	for key, e := range entries {
		list[key] = e.toDomain()
	}
	return list, path, nil
}

// Exists reports whether there is a list on this host.
func (l *PrinterList) Exists() bool {
	path := l.path
	if path == "" {
		var err error
		if path, err = DefaultPrinterList(); err != nil {
			return false
		}
	}
	_, err := os.Stat(path)
	return err == nil
}

// Lookup returns the entry for host. Its access code may be empty.
func (l *PrinterList) Lookup(_ context.Context, host string) (*domain.SlicerPrinter, error) {
	list, path, err := l.read()
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if p.Host == host {
			return &p, nil
		}
	}
	return nil, errors.New("replicator: no printer with host " + host + " in " + path)
}

// Sole returns the only Centauri Carbon 2 in the list. Its access code may be
// empty. It fails if the list has none or more than one.
func (l *PrinterList) Sole(_ context.Context) (*domain.SlicerPrinter, error) {
	list, path, err := l.read()
	if err != nil {
		return nil, err
	}
	var found []domain.SlicerPrinter
	for _, p := range list {
		if p.IsCC2() && p.Host != "" {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return nil, errors.New("replicator: no Centauri Carbon 2 in " + path)
	case 1:
		return &found[0], nil
	default:
		return nil, fmt.Errorf("replicator: %d Centauri Carbon 2 printers in %s; choose one", len(found), path)
	}
}
