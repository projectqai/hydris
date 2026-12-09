package hal

import (
	"context"
	"log/slog"
	"time"

	"github.com/projectqai/hydris/hal"
	worldpb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	locationOff    = "off"
	locationCoarse = "coarse"
	locationFine   = "fine"
	locationAuto   = "auto"

	// A device at rest reports nothing new, so its last fix is pushed again.
	locationRefresh = 30 * time.Second
	// The position lapses by itself once it is no longer pushed, as when
	// location is turned off, and is not kept across restarts.
	locationTTL = 2 * time.Minute
)

func locationSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "string",
		"title":       "Self Location",
		"description": "Report this node's position. Auto picks what suits the device best.",
		"default":     locationAuto,
		"oneOf": []interface{}{
			map[string]interface{}{"const": locationOff, "title": "Off"},
			map[string]interface{}{"const": locationCoarse, "title": "Coarse"},
			map[string]interface{}{"const": locationFine, "title": "Fine"},
			map[string]interface{}{"const": locationAuto, "title": "Auto"},
		},
	}
}

// locationAccuracy resolves the configured mode; false means do not locate.
func locationAccuracy(mode string) (hal.LocationAccuracy, bool) {
	if !hal.LocationSupported() {
		return "", false
	}
	switch mode {
	case locationCoarse:
		return hal.LocationCoarse, true
	case locationFine:
		return hal.LocationFine, true
	case locationAuto:
		return hal.AutoLocationAccuracy(), true
	}
	return "", false
}

func locationEntity(nodeEntityID string, fix hal.Location, now time.Time) *worldpb.Entity {
	geo := &worldpb.GeoSpatialComponent{
		Latitude:  fix.Latitude,
		Longitude: fix.Longitude,
		Altitude:  fix.Altitude,
	}
	if fix.AccuracyM > 0 || fix.VerticalAccuracyM > 0 {
		geo.Covariance = &worldpb.CovarianceMatrix{}
		if fix.AccuracyM > 0 {
			variance := fix.AccuracyM * fix.AccuracyM
			geo.Covariance.Mxx = proto.Float64(variance)
			geo.Covariance.Myy = proto.Float64(variance)
		}
		if fix.VerticalAccuracyM > 0 {
			geo.Covariance.Mzz = proto.Float64(fix.VerticalAccuracyM * fix.VerticalAccuracyM)
		}
	}
	return &worldpb.Entity{
		Id:  nodeEntityID,
		Geo: geo,
		Lifetime: &worldpb.Lifetime{
			Fresh: timestamppb.New(now),
			Until: timestamppb.New(now.Add(locationTTL)),
		},
	}
}

// watchLocation keeps the node entity's position current until ctx ends.
func watchLocation(ctx context.Context, logger *slog.Logger, client worldpb.WorldServiceClient, accuracy hal.LocationAccuracy) {
	node, err := client.GetLocalNode(ctx, &worldpb.GetLocalNodeRequest{})
	if err != nil || node.GetEntity() == nil {
		logger.Error("self location: no local node", "error", err)
		return
	}
	nodeEntityID := node.GetEntity().GetId()

	// Only the newest event matters: a fix, or nil once location is turned off.
	// One channel keeps them in order when location is turned off and on again.
	fixes := make(chan *hal.Location, 1)
	deliver := func(fix *hal.Location) {
		select {
		case <-fixes:
		default:
		}
		select {
		case fixes <- fix:
		default:
		}
	}
	stop := hal.WatchLocation(accuracy, func(fix hal.Location) { deliver(&fix) }, func() { deliver(nil) })
	defer stop()

	ticker := time.NewTicker(locationRefresh)
	defer ticker.Stop()

	var last *hal.Location
	for {
		select {
		case <-ctx.Done():
			return
		case last = <-fixes:
			if last == nil {
				continue
			}
		case <-ticker.C:
			if last == nil {
				continue
			}
		}
		if _, err := client.Push(ctx, &worldpb.EntityChangeRequest{
			Changes: []*worldpb.Entity{locationEntity(nodeEntityID, *last, time.Now())},
		}); err != nil && ctx.Err() == nil {
			logger.Error("self location: push failed", "error", err)
		}
	}
}
