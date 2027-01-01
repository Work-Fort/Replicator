package elegooslicer

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// 1 mm weighs 1 g, and with the second filament 2 g.
const gramPerMM = "; filament used [mm] = 100, 10\n; filament used [g] = 100, 20\n"

func near(a, b domain.FilamentUse) bool {
	d := math.Abs(a.PartG-b.PartG) + math.Abs(a.SupportsG-b.SupportsG) + math.Abs(a.PurgeG-b.PurgeG)
	return d < 1e-6
}

func TestProfileFilament(t *testing.T) {
	relative := `M83
;TYPE:Custom
G1 X10 E3 ; the line that primes the nozzle
;LAYER_CHANGE
;TYPE:Outer wall
G1 X1 Y1 E10
G1 E-2 F1800
G1 X5 Y5 F9000
G1 E2
G1 X2 E5
;TYPE:Support interface
G1 X2 E4
;LAYER_CHANGE
;TYPE:Prime tower
G1 E-1
T1
; FLUSH_START
G1 X0 E6
; FLUSH_END
G1 X1 E1
;TYPE:Inner wall
G3 X1 Y2 I1 J1 E.5
;LAYER_CHANGE
;TYPE:Support transition
T0
G1 E1
G1 X3 E2
` + gramPerMM
	absolute := `M82
; CHANGE_LAYER
; FEATURE: Outer wall
G92 E0
G1 X1 E10
G1 E8
G1 E10
G1 X2 E12.5
G92 E0
; FEATURE: Support
G1 X1 E1
; FEATURE: Floating vertical shell
G1 X1 E2
T255
G1 X1 E3
` + gramPerMM
	for name, c := range map[string]struct {
		gcode  string
		layers []domain.FilamentUse
	}{
		"relative, two tools": {relative, []domain.FilamentUse{{PartG: 15, SupportsG: 4, PurgeG: 3}, {PartG: 16, SupportsG: 4, PurgeG: 17}, {PartG: 16, SupportsG: 6, PurgeG: 17}}},
		"absolute":            {absolute, []domain.FilamentUse{{PartG: 14.5, SupportsG: 1}}},
		"by density": {"M83\n;LAYER_CHANGE\n;TYPE:Outer wall\nG1 X1 E1000\n; filament_density = 1.24\n; filament_diameter = 1.75\n",
			[]domain.FilamentUse{{PartG: 2.9825495255}}},
		"a line that is too long": {"M83\n; x = " + strings.Repeat("G1 X1 E9 ", 40000) + "\n;LAYER_CHANGE\n;TYPE:Brim\nG1 X1 E1\n" + gramPerMM, []domain.FilamentUse{{PartG: 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := FilamentProfiler{}.ProfileFilament(strings.NewReader(c.gcode))
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Layers) != len(c.layers) || !near(p.Total, c.layers[len(c.layers)-1]) {
				t.Fatalf("got %+v, want %+v", p, c.layers)
			}
			for i, want := range c.layers {
				if !near(p.Layers[i], want) {
					t.Errorf("up to layer %d: %+v, want %+v", i+1, p.Layers[i], want)
				}
			}
		})
	}

	p, err := FilamentProfiler{}.ProfileFilament(strings.NewReader(relative))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.Stopped(2), (domain.PrintFilament{FailedG: 20, PurgeG: 17}); math.Abs(got.FailedG-want.FailedG)+math.Abs(got.PurgeG-want.PurgeG) > 1e-6 || got.PartG+got.SupportsG != 0 {
		t.Errorf("stopped in layer 2: %+v, want %+v", got, want)
	}
	if p.Stopped(99) != p.Stopped(3) {
		t.Error("a layer after the last one is not the last one")
	}
}

// A file that does not say enough is never guessed at.
func TestProfileFilamentUnreadable(t *testing.T) {
	const print = "M83\n;LAYER_CHANGE\n;TYPE:Outer wall\nG1 X1 E10\n"
	for name, gcode := range map[string]string{
		"empty":          "",
		"no comments":    "M83\nG1 X1 E10\n" + gramPerMM,
		"no layers":      "M83\n;TYPE:Outer wall\nG1 X1 E10\n" + gramPerMM,
		"no types":       "M83\n;LAYER_CHANGE\nG1 X1 E10\n" + gramPerMM,
		"no weight":      print,
		"another weight": "T5\n" + print + "; filament used [mm] = 0, 10\n; filament used [g] = 0, 20\n",
		"prints nothing": "M83\n;LAYER_CHANGE\n;TYPE:Support\nG1 X1 E10\n" + gramPerMM,
		"no number":      print + "G1 X1 E1x\n" + gramPerMM,
		"infinite":       print + "G1 X1 EInf\n" + gramPerMM,
		"by volume":      "M200 D1.75\n" + print + gramPerMM,
	} {
		if p, err := (FilamentProfiler{}).ProfileFilament(strings.NewReader(gcode)); !errors.Is(err, domain.ErrNoFilamentProfile) {
			t.Errorf("%s: %+v, %v", name, p, err)
		}
	}
}
