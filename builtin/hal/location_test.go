package hal

import (
	"testing"
	"time"

	"github.com/projectqai/hydris/hal"
	"google.golang.org/protobuf/proto"
)

func withLocationPlatform(t *testing.T, auto hal.LocationAccuracy) {
	t.Helper()
	saved := hal.P
	t.Cleanup(func() { hal.P = saved })
	hal.P = hal.Platform{
		LocationAuto: auto,
		LocationWatch: func(hal.LocationAccuracy, func(hal.Location), func()) func() {
			return func() {}
		},
	}
}

func TestLocationAccuracy(t *testing.T) {
	withLocationPlatform(t, hal.LocationFine)
	for _, c := range []struct {
		mode string
		want hal.LocationAccuracy
		ok   bool
	}{
		{locationOff, "", false},
		{locationCoarse, hal.LocationCoarse, true},
		{locationFine, hal.LocationFine, true},
		{locationAuto, hal.LocationFine, true},
		{"bogus", "", false},
	} {
		got, ok := locationAccuracy(c.mode)
		if got != c.want || ok != c.ok {
			t.Errorf("%q: got %q %v, want %q %v", c.mode, got, ok, c.want, c.ok)
		}
	}
}

func TestLocationAccuracyUnsupported(t *testing.T) {
	saved := hal.P
	t.Cleanup(func() { hal.P = saved })
	hal.P = hal.Platform{}
	if _, ok := locationAccuracy(locationAuto); ok {
		t.Error("a platform without location must not locate")
	}
	if _, ok := halConfigSchema().Fields["properties"].GetStructValue().Fields["location"]; ok {
		t.Error("a platform without location must not offer the setting")
	}
}

func TestLocationSchemaOffered(t *testing.T) {
	withLocationPlatform(t, hal.LocationCoarse)
	if _, ok := halConfigSchema().Fields["properties"].GetStructValue().Fields["location"]; !ok {
		t.Error("a platform with location must offer the setting")
	}
}

func TestLocationEntity(t *testing.T) {
	now := time.Unix(1000, 0)
	e := locationEntity("node.a", hal.Location{
		Latitude: 52.5, Longitude: 13.4, Altitude: proto.Float64(40), AccuracyM: 10, VerticalAccuracyM: 3,
	}, now)
	if e.GetId() != "node.a" || e.GetGeo().GetLatitude() != 52.5 || e.GetGeo().GetLongitude() != 13.4 || e.GetGeo().GetAltitude() != 40 {
		t.Errorf("unexpected entity: %v", e)
	}
	c := e.GetGeo().GetCovariance()
	if c.GetMxx() != 100 || c.GetMyy() != 100 || c.GetMzz() != 9 {
		t.Errorf("unexpected covariance: %v", c)
	}
	if !e.GetLifetime().GetUntil().AsTime().Equal(now.Add(locationTTL)) {
		t.Errorf("unexpected until: %v", e.GetLifetime().GetUntil())
	}
	if locationEntity("node.a", hal.Location{}, now).GetGeo().Covariance != nil {
		t.Error("unknown accuracy must leave the covariance unset")
	}
}
