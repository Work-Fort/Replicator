package elegooslicer

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// FilamentProfiler reads from a G-code file where its filament goes. It knows the
// comments of ElegooSlicer, OrcaSlicer and Bambu Studio (;TYPE:, ; FEATURE:,
// ;LAYER_CHANGE, ; CHANGE_LAYER, ; FLUSH_START).
type FilamentProfiler struct{}

var _ domain.FilamentProfiler = FilamentProfiler{}

const (
	// maxTool is the highest tool a file can print with: T255 and T1000 are commands.
	maxTool = 63
	// maxLayers bounds what a file can make the profile hold.
	maxLayers = 100_000
	// maxGCodeLine is how much of a line is looked at.
	maxGCodeLine = 64 << 10
)

type bucket int

const (
	bucketPart bucket = iota
	bucketSupports
	bucketPurge
	buckets
)

// extruded is the filament of each tool and bucket, in mm.
type extruded [][buckets]float64

func (e *extruded) add(tool int, b bucket, mm float64) {
	for len(*e) <= tool {
		*e = append(*e, [buckets]float64{})
	}
	(*e)[tool][b] += mm
}

// gcodeState is what the lines up to here say.
type gcodeState struct {
	layers   []extruded // before the first layer, then each layer
	typed    bool       // there was a comment that says what is printed
	kind     bucket
	flushing bool
	tool     int
	relative bool
	last     float64 // the E axis, where it is absolute
	// owed is what each tool has pulled back. Feeding it again prints nothing.
	owed map[int]float64
	// config and stats are the values at the end of the file.
	values map[string][]float64
}

// ProfileFilament implements domain.FilamentProfiler.
func (FilamentProfiler) ProfileFilament(r io.Reader) (*domain.FilamentProfile, error) {
	s := gcodeState{layers: make([]extruded, 1), owed: map[int]float64{}, values: map[string][]float64{}}
	in := bufio.NewReaderSize(r, maxGCodeLine)
	for {
		line, err := in.ReadSlice('\n')
		for more := err; errors.Is(more, bufio.ErrBufferFull); { // the rest of a line that is too long
			line = append([]byte(nil), line...)
			_, more = in.ReadSlice('\n')
			err = more
		}
		if perr := s.line(strings.TrimSpace(string(line))); perr != nil {
			return nil, perr
		}
		if errors.Is(err, io.EOF) {
			return s.profile()
		}
		if err != nil {
			return nil, err
		}
	}
}

func unreadable(why string) error {
	return fmt.Errorf("%w: %s", domain.ErrNoFilamentProfile, why)
}

func (s *gcodeState) line(line string) error {
	if line == "" {
		return nil
	}
	if line[0] == ';' {
		return s.comment(strings.TrimSpace(line[1:]))
	}
	line, _, _ = strings.Cut(line, ";")
	word, args, _ := strings.Cut(strings.TrimSpace(line), " ")
	switch word {
	case "G0", "G1", "G2", "G3":
		return s.move(args)
	case "M82", "M83":
		s.relative = word == "M83"
	case "G92":
		if e, ok, err := axis(args, 'E'); err != nil {
			return err
		} else if ok || strings.TrimSpace(args) == "" {
			s.last = e
		}
	case "M200":
		if d, ok, _ := axis(args, 'D'); ok && d != 0 {
			return unreadable("it extrudes by volume")
		}
	default:
		if n, err := strconv.Atoi(strings.TrimPrefix(word, "T")); word[0] == 'T' && err == nil && n >= 0 && n <= maxTool {
			s.tool = n
		}
	}
	return nil
}

func (s *gcodeState) comment(c string) error {
	switch c {
	case "LAYER_CHANGE", "CHANGE_LAYER":
		if len(s.layers) > maxLayers {
			return unreadable("it has too many layers")
		}
		s.layers = append(s.layers, nil)
		return nil
	case "FLUSH_START", "FLUSH_END":
		s.flushing = c == "FLUSH_START"
		return nil
	}
	kind, ok := strings.CutPrefix(c, "TYPE:")
	if !ok {
		kind, ok = strings.CutPrefix(c, "FEATURE:")
	}
	if ok {
		s.typed = true
		switch kind = strings.ToLower(strings.TrimSpace(kind)); {
		case strings.HasPrefix(kind, "support"):
			s.kind = bucketSupports
		case kind == "prime tower", kind == "wipe tower", kind == "custom":
			s.kind = bucketPurge // custom is the line that primes the nozzle
		default:
			s.kind = bucketPart
		}
		return nil
	}
	if name, value, ok := strings.Cut(c, " = "); ok {
		switch name {
		case "filament used [mm]", "filament used [g]", "filament_density", "filament_diameter":
			s.values[name] = parseFloats(value)
		}
	}
	return nil
}

// axis returns the value of one axis among the arguments of a command.
func axis(args string, name byte) (float64, bool, error) {
	for _, f := range strings.Fields(args) {
		if f[0] != name {
			continue
		}
		v, err := strconv.ParseFloat(f[1:], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false, unreadable("a number is not one")
		}
		return v, true, nil
	}
	return 0, false, nil
}

func (s *gcodeState) move(args string) error {
	e, ok, err := axis(args, 'E')
	if err != nil || !ok {
		return err
	}
	if !s.relative {
		e, s.last = e-s.last, e
	}
	if e <= 0 {
		s.owed[s.tool] -= e
		return nil
	}
	paid := min(e, s.owed[s.tool])
	s.owed[s.tool] -= paid
	if e -= paid; e <= 0 {
		return nil
	}
	kind := s.kind
	if s.flushing || !strings.ContainsAny(args, "XYIJ") { // nothing is printed on the spot
		kind = bucketPurge
	}
	s.layers[len(s.layers)-1].add(s.tool, kind, e)
	return nil
}

// gramsPerMM is the weight of each tool's filament, 0 where the file does not say.
func (s *gcodeState) gramsPerMM(used []bool) []float64 {
	out := make([]float64, len(used))
	density, diameter := s.values["filament_density"], s.values["filament_diameter"]
	mm, g := s.values["filament used [mm]"], s.values["filament used [g]"]
	n, nth := 0, 0
	for _, u := range used {
		if u {
			n++
		}
	}
	for tool, u := range used {
		if !u {
			continue
		}
		i := tool // the totals have every filament, or only those that are used
		if len(mm) == n {
			i = nth
		}
		nth++
		switch {
		case tool < len(density) && tool < len(diameter) && density[tool] > 0 && diameter[tool] > 0:
			out[tool] = math.Pi / 4 * diameter[tool] * diameter[tool] * density[tool] / 1000
		case len(mm) == len(g) && i < len(mm) && mm[i] > 0 && g[i] > 0:
			out[tool] = g[i] / mm[i]
		}
	}
	return out
}

func (s *gcodeState) profile() (*domain.FilamentProfile, error) {
	if !s.typed || len(s.layers) < 2 {
		return nil, unreadable("it does not say what is printed in which layer")
	}
	var used []bool
	part := 0.0
	for _, l := range s.layers {
		for tool, mm := range l {
			for len(used) <= tool {
				used = append(used, false)
			}
			used[tool] = used[tool] || mm != [buckets]float64{}
			part += mm[bucketPart]
		}
	}
	if part <= 0 {
		return nil, unreadable("it prints nothing")
	}
	weight := s.gramsPerMM(used)
	out := &domain.FilamentProfile{}
	for i, l := range s.layers {
		for tool, mm := range l {
			if !used[tool] {
				continue
			}
			w := weight[tool]
			if w <= 0 {
				return nil, unreadable("it does not say how much its filament weighs")
			}
			out.Total.PartG += mm[bucketPart] * w
			out.Total.SupportsG += mm[bucketSupports] * w
			out.Total.PurgeG += mm[bucketPurge] * w
		}
		if i > 0 { // what comes before the first layer is in it
			out.Layers = append(out.Layers, out.Total)
		}
	}
	if sum := out.Total.PartG + out.Total.SupportsG + out.Total.PurgeG; math.IsInf(sum, 0) || math.IsNaN(sum) {
		return nil, unreadable("its numbers are too large")
	}
	return out, nil
}
