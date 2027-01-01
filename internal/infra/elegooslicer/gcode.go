package elegooslicer

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

var (
	gcodeKV     = regexp.MustCompile(`^; ([^=]+?) = (.*)$`)
	gcodeHeader = regexp.MustCompile(`^; ([a-z_ ]+): (.*)$`)
	durationTok = regexp.MustCompile(`(\d+)([dhms])`)
)

// ParseGCode reads the header, the statistics block after
// EXECUTABLE_BLOCK_END and the CONFIG_BLOCK of a G-code file written by
// ElegooSlicer (GCode.cpp, GCodeProcessor.cpp).
func ParseGCode(path string) (*domain.SlicePlate, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	p, err := parseGCode(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	p.GCodePath = path
	return p, nil
}

func parseGCode(r io.Reader) (*domain.SlicePlate, error) {
	p := &domain.SlicePlate{Settings: map[string]string{}}
	stats := map[string]string{}
	header := map[string]string{}
	inConfig := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, ";") {
			continue
		}
		switch strings.TrimSpace(line) {
		case "; CONFIG_BLOCK_START":
			inConfig = true
			continue
		case "; CONFIG_BLOCK_END":
			inConfig = false
			continue
		case "; THUMBNAIL_BLOCK_START":
			p.HasThumbnail = true
		}
		if strings.HasPrefix(line, "; thumbnail begin") || strings.HasPrefix(line, "; thumbnail_PNG begin") ||
			strings.HasPrefix(line, "; thumbnail_JPG begin") || strings.HasPrefix(line, "; thumbnail_QOI begin") {
			p.HasThumbnail = true
		}
		if m := gcodeKV.FindStringSubmatch(line); m != nil {
			if inConfig {
				p.Settings[m[1]] = m[2]
			} else {
				stats[m[1]] = m[2]
			}
		} else if m := gcodeHeader.FindStringSubmatch(line); m != nil {
			header[m[1]] = m[2]
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	p.EstimatedTime = parseDuration(stats["estimated printing time (normal mode)"])
	p.FirstLayerTime = parseDuration(stats["estimated first layer printing time (normal mode)"])
	if n, err := strconv.Atoi(stats["total layers count"]); err == nil {
		p.Layers = n
	} else if n, err := strconv.Atoi(header["total layer number"]); err == nil {
		p.Layers = n
	}
	p.MaxZ, _ = strconv.ParseFloat(header["max_z_height"], 64)
	p.FilamentUsedMM = parseFloats(stats["filament used [mm]"])
	p.FilamentUsedCM3 = parseFloats(stats["filament used [cm3]"])
	p.FilamentUsedG = parseFloats(stats["filament used [g]"])
	if v, ok := stats["total filament used [g]"]; ok {
		p.TotalFilamentG, _ = strconv.ParseFloat(strings.TrimSpace(v), 64)
	} else {
		for _, g := range p.FilamentUsedG {
			p.TotalFilamentG += g
		}
	}
	p.FilamentCost, _ = strconv.ParseFloat(strings.TrimSpace(stats["total filament cost"]), 64)
	if bt, err := domain.ParseBedType(p.Settings["curr_bed_type"]); err == nil {
		p.BedType = bt
		key := BedTempKey(bt)
		p.BedTemp = parseInts(p.Settings[key])
		p.BedTempInitialLayer = parseInts(p.Settings[key+"_initial_layer"])
	}
	if p.EstimatedTime == 0 && p.Layers == 0 {
		return p, fmt.Errorf("no slicing statistics found")
	}
	return p, nil
}

// parseDuration parses the slicer's "1d 2h 3m 4s" (get_time_dhms).
func parseDuration(s string) domain.Duration {
	var d time.Duration
	unit := map[string]time.Duration{"d": 24 * time.Hour, "h": time.Hour, "m": time.Minute, "s": time.Second}
	for _, m := range durationTok.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.Atoi(m[1])
		d += time.Duration(n) * unit[m[2]]
	}
	return domain.Duration(d)
}

func parseFloats(s string) []float64 {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []float64
	for _, f := range strings.Split(s, ",") {
		v, err := strconv.ParseFloat(strings.TrimSpace(f), 64)
		if err != nil {
			return nil
		}
		out = append(out, v)
	}
	return out
}

func parseInts(s string) []int {
	var out []int
	for _, f := range parseFloats(s) {
		out = append(out, int(f))
	}
	return out
}
