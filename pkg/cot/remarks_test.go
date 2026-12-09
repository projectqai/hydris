package cot

import (
	"strings"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestSIDCToCoTType(t *testing.T) {
	for sidc, want := range map[string]string{
		"SHGPEXN---*****": "a-h-G-E-X-N", // hostile equipment
		"SFGPUCI---*****": "a-f-G-U-C-I", // friendly infantry
		"SUAPMFQ---*****": "a-u-A-M-F-Q", // unknown drone
		"SNSP------*****": "a-n-S",       // neutral sea surface, no function
		"SFGP-----------": "a-f-G",
		"sfgpucr--------": "a-f-G-U-C-R", // lower case
		"SDGPUCI---*****": "a-f-G-U-C-I", // exercise friend
		"GHGPGPP---****X": "a-h-G",       // tactical graphic: no type tree
		"SH":              "a-u-G",
	} {
		if got := sidcToCoTType(sidc); got != want {
			t.Errorf("sidcToCoTType(%q) = %q, want %q", sidc, got, want)
		}
	}
}

// testDetection is a detection as a plugin makes it: one entity with
// symbol, area circle and measurements.
func testDetection() *pb.Entity {
	at := timestamppb.New(mustTime("2026-11-19T17:25:57Z"))
	return &pb.Entity{
		Id:     "detection.1",
		Label:  proto.String("Hot spot — 41.0 °C — 17:25:58 UTC"),
		Geo:    &pb.GeoSpatialComponent{Latitude: 52.5175, Longitude: 13.5097},
		Symbol: &pb.SymbolComponent{MilStd2525C: "SHGPEXN---*****"},
		Detection: &pb.DetectionComponent{
			DetectorEntityId: proto.String("sensor.1"),
			Classification:   proto.String("Hot spot"),
		},
		Shape: &pb.GeoShapeComponent{Geometry: &pb.Geometry{Planar: &pb.PlanarGeometry{
			Plane: &pb.PlanarGeometry_Circle{Circle: &pb.PlanarCircle{
				Center:  &pb.PlanarPoint{Latitude: 52.5175, Longitude: 13.5097},
				RadiusM: 50,
			}},
		}}},
		Classification: &pb.ClassificationComponent{Identity: pb.ClassificationIdentity_ClassificationIdentityHostile.Enum()},
		Metric: &pb.MetricComponent{Metrics: []*pb.Metric{
			{Unit: pb.MetricUnit_MetricUnitCelsius, Kind: pb.MetricKind_MetricKindTemperature.Enum(), Label: proto.String("Surface"), MeasuredAt: at, Val: &pb.Metric_Float{Float: 41}, Alerting: pb.AlertLevel_AlertLevelAlarm.Enum()},
			{Unit: pb.MetricUnit_MetricUnitMeter, Label: proto.String("Radius"), Val: &pb.Metric_Double{Double: 50}},
			{Label: proto.String("Area (m²)"), Val: &pb.Metric_Double{Double: 7854}},
		}},
	}
}

func TestEntityRemarks(t *testing.T) {
	got := EntityRemarks(testDetection())
	want := strings.Join([]string{
		"Hot spot, detected by sensor.1",
		"Surface (Temperature): 41 °C [ALARM] at 2026-11-19T17:25:57Z",
		"Radius: 50 m",
		"Area (m²): 7854",
	}, "\n")
	if got != want {
		t.Fatalf("remarks:\n%s\nwant:\n%s", got, want)
	}
	if EntityRemarks(&pb.Entity{Id: "plain"}) != "" {
		t.Fatal("an entity without detection or metrics has no remarks")
	}
}

func TestDetectionToCoT(t *testing.T) {
	e := testDetection()
	marker, err := EntityToCoT(e)
	if err != nil {
		t.Fatal(err)
	}
	m := string(marker)
	for _, w := range []string{
		`type="a-h-G-E-X-N"`,
		`<link uid="sensor.1" relation="p-p">`,
		`Surface (Temperature): 41 °C [ALARM]`,
	} {
		if !strings.Contains(m, w) {
			t.Errorf("marker lacks %s:\n%s", w, m)
		}
	}

	shape, err := EntityToShapeCoT(e)
	if err != nil {
		t.Fatal(err)
	}
	s := string(shape)
	// hostile: opaque red outline, translucent red fill
	for _, w := range []string{
		`type="u-d-c-c"`,
		`<strokeColor value="-65536">`,   // 0xFFFF0000
		`<fillColor value="1090453504">`, // 0x40FF0000
		`Radius: 50 m`,
	} {
		if !strings.Contains(s, w) {
			t.Errorf("shape lacks %s:\n%s", w, s)
		}
	}
}

func TestShapeOnlyEntityHasNoMarker(t *testing.T) {
	e := testDetection()
	e.Symbol = nil
	marker, err := EntityToCoT(e)
	if err != nil || marker != nil {
		t.Fatalf("a shape without symbol got a marker: %s %v", marker, err)
	}
	// its color still comes from the classification
	shape, _ := EntityToShapeCoT(e)
	if !strings.Contains(string(shape), `<strokeColor value="-65536">`) {
		t.Fatalf("shape-only hostile entity not red:\n%s", shape)
	}
}

func TestAffiliationColors(t *testing.T) {
	for aff, want := range map[byte]uint32{'F': 0x00A8FF, 'H': 0xFF0000, 'S': 0xFF0000, 'N': 0x00C000, 'U': 0xFFFF00, 'P': 0xFFFF00} {
		if got, ok := affiliationColor(aff); !ok || got != want {
			t.Errorf("affiliationColor(%c) = %06x, %v", aff, got, ok)
		}
	}
	if _, ok := affiliationColor(0); ok {
		t.Error("no affiliation must leave ATAK's default")
	}
}

func TestEveryMetricUnitHasASymbol(t *testing.T) {
	for v, name := range pb.MetricUnit_name {
		u := pb.MetricUnit(v)
		if u == pb.MetricUnit_MetricUnitUnspecified {
			continue
		}
		if _, ok := unitSymbols[u]; !ok {
			t.Errorf("%s has no display symbol", name)
		}
	}
}

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}
