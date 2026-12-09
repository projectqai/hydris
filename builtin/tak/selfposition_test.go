package view

import (
	"testing"
	"time"
)

func TestSelfPositionEntity(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	report := `<event version="2.0" uid="ANDROID-0123456789abcdef" type="a-f-G-U-C" time="2026-11-24T12:00:00Z" start="2026-11-24T12:00:00Z" stale="2026-11-24T12:06:00Z" how="m-g"><point lat="52.5" lon="13.4" hae="40.0" ce="5.0" le="9999999.0"/><detail><takv platform="ATAK-CIV"/></detail></event>`

	e := selfPositionEntity("node.x", []byte(report), now)
	if e == nil {
		t.Fatal("no position from a self report")
	}
	if e.Id != "node.x" {
		t.Errorf("id = %q, want node.x", e.Id)
	}
	if e.Geo.Latitude != 52.5 || e.Geo.Longitude != 13.4 || e.Geo.GetAltitude() != 40 {
		t.Errorf("geo = %v", e.Geo)
	}
	if e.Geo.Covariance.GetMxx() != 25 || e.Geo.Covariance.Mzz != nil {
		t.Errorf("covariance = %v, want mxx 25 and no mzz", e.Geo.Covariance)
	}
	if got := e.Lifetime.Until.AsTime(); !got.Equal(now.Add(6 * time.Minute)) {
		t.Errorf("until = %v, want the report's stale time", got)
	}
}

func TestSelfPositionEntityNoFix(t *testing.T) {
	now := time.Now()
	for name, report := range map[string]string{
		"no fix":  `<event uid="A" type="a-f-G-U-C"><point lat="0" lon="0" hae="9999999.0" ce="9999999.0" le="9999999.0"/><detail><takv/></detail></event>`,
		"garbage": `<event`,
	} {
		if e := selfPositionEntity("node.x", []byte(report), now); e != nil {
			t.Errorf("%s: got %v, want none", name, e)
		}
	}

	report := `<event uid="A" type="a-f-G-U-C" stale="bogus"><point lat="1" lon="2" hae="9999999.0" ce="9999999.0" le="9999999.0"/><detail><takv/></detail></event>`
	e := selfPositionEntity("node.x", []byte(report), now)
	if e == nil || e.Geo.Altitude != nil || e.Geo.Covariance != nil {
		t.Fatalf("got %v, want a position without altitude or covariance", e)
	}
	if got := e.Lifetime.Until.AsTime(); !got.Equal(now.Add(selfPositionTTL)) {
		t.Errorf("until = %v, want now + ttl", got)
	}
}
