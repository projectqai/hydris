package view

import (
	"encoding/xml"
	"time"

	"github.com/projectqai/hydris/pkg/cot"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// With self_position on, where the TAK client on this device says it is
// becomes the node's position: the phone has one position, and ATAK may know
// it when hydris itself cannot locate (no location permission, or a position
// ATAK takes from an external GPS or a manual entry).

// cotUnknown is what CoT puts in hae, ce and le when it does not know them.
const cotUnknown = 9999999

// selfPositionTTL bounds a self position whose report has no usable stale
// time. The position lapses by itself once ATAK stops reporting.
const selfPositionTTL = 2 * time.Minute

// selfPositionEntity is the node's position from a client's self report, or
// nil when the report holds none.
func selfPositionEntity(nodeID string, data []byte, now time.Time) *pb.Entity {
	var ev cot.Event
	if err := xml.Unmarshal(data, &ev); err != nil {
		return nil
	}
	p := ev.Point
	// ATAK without a fix reports itself at 0,0
	if p.Lat == 0 && p.Lon == 0 {
		return nil
	}
	if p.Lat < -90 || p.Lat > 90 || p.Lon < -180 || p.Lon > 180 {
		return nil
	}

	geo := &pb.GeoSpatialComponent{Latitude: p.Lat, Longitude: p.Lon}
	if p.Hae < cotUnknown {
		geo.Altitude = proto.Float64(p.Hae)
	}
	// ce and le are 1-sigma circular and linear errors in meters
	if (p.CE > 0 && p.CE < cotUnknown) || (p.LE > 0 && p.LE < cotUnknown) {
		geo.Covariance = &pb.CovarianceMatrix{}
		if p.CE > 0 && p.CE < cotUnknown {
			geo.Covariance.Mxx = proto.Float64(p.CE * p.CE)
			geo.Covariance.Myy = proto.Float64(p.CE * p.CE)
		}
		if p.LE > 0 && p.LE < cotUnknown {
			geo.Covariance.Mzz = proto.Float64(p.LE * p.LE)
		}
	}

	until := now.Add(selfPositionTTL)
	if stale, err := time.Parse(time.RFC3339, ev.Stale); err == nil && stale.After(now) {
		until = stale
	}

	return &pb.Entity{
		Id:  nodeID,
		Geo: geo,
		Lifetime: &pb.Lifetime{
			Fresh: timestamppb.New(now),
			Until: timestamppb.New(until),
		},
	}
}
