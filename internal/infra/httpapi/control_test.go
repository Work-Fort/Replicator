package httpapi

import (
	"encoding/json"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs/linktest"
)

// TestControlAvailabilityVectors runs the shared vectors: what a bridge says of the
// control of its printer, and how a status shows it.
func TestControlAvailabilityVectors(t *testing.T) {
	type vector struct {
		ID         string          `json:"id"`
		Body       json.RawMessage `json:"body"`
		MayControl bool            `json:"may_control"`
	}
	var v struct {
		Statuses    []vector `json:"statuses"`
		LinkUpdates []vector `json:"link_updates"`
	}
	linktest.Load(t, "replicator_stats_v1.json", &v)
	if len(v.Statuses) == 0 || len(v.LinkUpdates) == 0 {
		t.Fatal("no vectors")
	}
	for _, c := range v.LinkUpdates {
		f, err := decodeBridgeFrame(c.Body)
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		u, err := linkUpdateFromProto(f.GetLinkUpdate())
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		// A connection that is not up controls nothing either.
		may := u.Phase == domain.LinkUp && domain.EffectiveControl(u.AllowControl, u.Control) == domain.ControlAvailable
		if may != c.MayControl || controlsToProto[u.Control] != f.GetLinkUpdate().GetControlAvailability() {
			t.Errorf("%s: %+v, want may_control %v", c.ID, u, c.MayControl)
		}
	}
	for _, c := range v.Statuses {
		in := &replicatorv1.PrinterStatus{}
		if err := protojson.Unmarshal(c.Body, in); err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		control := bridgeControls[in.GetControlAvailability()]
		out := readingToProto(domain.PrinterReading{Control: control})
		if out.GetControlAvailability() != in.GetControlAvailability() {
			t.Errorf("%s: %v", c.ID, out)
		}
	}
	if d := driverToProto(domain.DriverBambuLAN); d != replicatorv1.PrinterDriver_PRINTER_DRIVER_BAMBU_LAN {
		t.Errorf("the driver is %v", d)
	}
	if c := bridgeControls[99]; c != domain.ControlUnknown {
		t.Errorf("a value that is not known is %v", c)
	}
}

func TestBridgeHelloDriver(t *testing.T) {
	for d, want := range map[replicatorv1.PrinterDriver]domain.PrinterDriver{
		replicatorv1.PrinterDriver_PRINTER_DRIVER_BAMBU_LAN:   domain.DriverBambuLAN,
		replicatorv1.PrinterDriver_PRINTER_DRIVER_ELEGOO_CC2:  domain.DriverElegooCC2,
		replicatorv1.PrinterDriver_PRINTER_DRIVER_UNSPECIFIED: 0,
		99: 0,
	} {
		h, err := helloFromProto(&replicatorv1.BridgeHello{PrinterId: "prt_a", Driver: d})
		if h.Driver != want || (err != nil) != (want == 0) {
			t.Errorf("%v: %v, %v", d, h.Driver, err)
		}
	}
}
