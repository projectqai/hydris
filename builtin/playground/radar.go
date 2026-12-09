package playground

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/builtin/artifacts"
	"github.com/projectqai/hydris/builtin/controller"
	"github.com/projectqai/hydris/goclient"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const maxHistoryPoints = 60

const (
	defaultRadarLat = 51.9555
	defaultRadarLon = 4.1694
	defaultRadarAlt = 16.0
)

//go:embed drone.png
var droneImage []byte

// --- Configuration ---

type BlankingSector struct {
	Angle   float64
	Span    float64
	Enabled bool
}

type RadarConfig struct {
	GroundLevel      float64 `json:"ground_level"`
	Orientation      float64 `json:"orientation"`
	RangeKM          float64 `json:"range_km"`
	AltitudeMargin   float64 `json:"altitude_margin"`
	MaxDroneSpeedKmh float64 `json:"max_drone_speed_kmh"`
	TrackHistory     bool    `json:"track_history"`
	OnlyAlarms       bool    `json:"only_alarms"`
	ShowDrone        bool    `json:"show_drone"`
	ShowSuspected    bool    `json:"show_suspected"`
	ShowFixedWing    bool    `json:"show_fixed_wing"`
	ShowBird         bool    `json:"show_bird"`
	ShowVehicle      bool    `json:"show_vehicle"`
	TrackCount       int     `json:"track_count"`
	UpdateIntervalMs int     `json:"update_interval_ms"`
	Blanking1Angle   float64 `json:"blanking_1_angle"`
	Blanking1Span    float64 `json:"blanking_1_span"`
	Blanking1Enabled bool    `json:"blanking_1_enabled"`
	Blanking2Angle   float64 `json:"blanking_2_angle"`
	Blanking2Span    float64 `json:"blanking_2_span"`
	Blanking2Enabled bool    `json:"blanking_2_enabled"`
}

// radarGeo holds the radar's current geo position, updated by a watcher
// when the user moves the entity on the map.
type radarGeo struct {
	mu        sync.Mutex
	latitude  float64
	longitude float64
	altitude  float64
}

func (g *radarGeo) get() (lat, lon, alt float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.latitude, g.longitude, g.altitude
}

func (g *radarGeo) set(lat, lon, alt float64) {
	g.mu.Lock()
	g.latitude = lat
	g.longitude = lon
	g.altitude = alt
	g.mu.Unlock()
}

// --- Track types ---

type trackClass struct {
	name    string
	sidc    string // MIL-STD-2525C
	minAlt  float64
	maxAlt  float64
	minSpd  float64
	maxSpd  float64
	minRCS  float64
	maxRCS  float64
	isAlarm bool
	widthM  float32
	heightM float32
	depthM  float32
}

var trackClasses = []trackClass{
	{"drone", "SHAPUF----*****", 10, 200, 2, 27, -25, -10, true, 0.5, 0.2, 0.5},
	{"drone", "SHAPUF----*****", 10, 200, 2, 27, -25, -10, true, 0.5, 0.2, 0.5},
	{"suspected_drone", "SUSPUF----*****", 10, 300, 2, 30, -28, -8, true, 0.6, 0.25, 0.6},
	{"fixed_wing", "SNAPMF----*****", 100, 2000, 30, 130, -5, 15, false, 15, 4, 12},
	{"bird", "SUPAP-----*****", 0, 150, 1, 35, -35, -15, false, 0.8, 0.3, 0.4},
	{"vehicle", "SNGPU-----*****", 0, 5, 1, 30, -10, 5, false, 2, 1.5, 4.5},
}

type simTrack struct {
	id       string
	class    trackClass
	azimuth  float64 // degrees from north
	rangeM   float64
	altM     float64
	speedMps float64
	heading  float64
	score    float64
	rcs      float64 // dBm²
	history  []*pb.PlanarPoint
	// unseen for this long yet (s): a dropout, or the wait before a new
	// target enters. Past the track's ttl the engine expires it, and it is
	// regained later under the same id.
	hidden float64
	// hidden for this long in all, this dropout (s)
	hiddenTotal float64
}

// Dropouts, so that the timeline shows tracks lost and regained: a short
// one leaves a track stale for a while, a long one outlasts its ttl and
// the track expires before it is regained.
const (
	dropoutPerSec = 1.0 / 75 // chance a seen track starts a dropout, per second
	shortDropoutP = 0.6      // of the dropouts, this many are short
)

func dropoutDuration() float64 {
	if rand.Float64() < shortDropoutP {
		return 4 + rand.Float64()*6 // stale, not expired
	}
	return 20 + rand.Float64()*40 // expired, then regained
}

func runRadar(ctx context.Context, logger *slog.Logger, entity *pb.Entity, ready func()) error {
	cfg := RadarConfig{
		GroundLevel:      5.0,
		Orientation:      0,
		RangeKM:          5.0,
		AltitudeMargin:   5.0,
		MaxDroneSpeedKmh: 30.0,
		TrackHistory:     true,
		ShowDrone:        true,
		ShowSuspected:    true,
		ShowFixedWing:    true,
		ShowBird:         true,
		ShowVehicle:      true,
		TrackCount:       8,
		UpdateIntervalMs: 1000,
	}
	if entity.Config != nil && entity.Config.Value != nil {
		b, _ := entity.Config.Value.MarshalJSON()
		_ = json.Unmarshal(b, &cfg)
	}
	if cfg.RangeKM <= 0 {
		cfg.RangeKM = 5.0
	}
	if cfg.TrackCount <= 0 {
		cfg.TrackCount = 8
	}
	if cfg.UpdateIntervalMs < 200 {
		cfg.UpdateIntervalMs = 1000
	}

	blankingSectors := []BlankingSector{
		{Angle: cfg.Blanking1Angle, Span: cfg.Blanking1Span, Enabled: cfg.Blanking1Enabled},
		{Angle: cfg.Blanking2Angle, Span: cfg.Blanking2Span, Enabled: cfg.Blanking2Enabled},
	}

	// Geo position: use the entity's current geo if already placed on the map,
	// otherwise push a default. The user can reposition via the map UI;
	// we watch for changes below.
	geo := &radarGeo{
		latitude:  defaultRadarLat,
		longitude: defaultRadarLon,
		altitude:  defaultRadarAlt,
	}
	if entity.Geo != nil {
		geo.set(entity.Geo.Latitude, entity.Geo.Longitude, entity.Geo.GetAltitude())
	}

	ready()

	lat, lon, alt := geo.get()
	logger.Info("Starting simulated radar",
		"entityID", entity.Id,
		"lat", lat, "lon", lon,
		"range_km", cfg.RangeKM,
		"tracks", cfg.TrackCount,
	)

	radarEntityID := entity.Id
	coverageEntities, coverageIDs := buildRadarCoverage(radarEntityID, cfg, blankingSectors)

	pushEntities := []*pb.Entity{{
		Id: radarEntityID,
		Geo: &pb.GeoSpatialComponent{
			Longitude: lon,
			Latitude:  lat,
			Altitude:  proto.Float64(alt),
		},
		Classification: &pb.ClassificationComponent{
			Taxonomy: []*pb.ClassificationTaxonomy{{
				Kind: &pb.ClassificationTaxonomy_Equipment{
					Equipment: &pb.EquipmentTaxonomy{
						Sensor: &pb.EquipmentTaxonomySensor{
							Kind: &pb.EquipmentTaxonomySensor_Radar{Radar: &pb.EquipmentTaxonomySensorRadar{}},
						},
					},
				},
			}},
		},
		Sensor: &pb.SensorComponent{
			Coverage: coverageIDs,
		},
	}}
	pushEntities = append(pushEntities, coverageEntities...)

	imageID := radarEntityID + ".droneimage"
	pushEntities = append(pushEntities, &pb.Entity{
		Id:      imageID,
		Label:   proto.String("droneimage"),
		Routing: &pb.Routing{Channels: []*pb.Channel{{}}},
		Artifact: &pb.ArtifactComponent{
			Id:          imageID,
			ContentType: "image/png",
		},
	})

	if err := controller.Push(ctx, controllerName, pushEntities...); err != nil {
		return err
	}

	if store := artifacts.Server; store != nil {
		if err := store.Local().Put(ctx, imageID, bytes.NewReader(droneImage)); err != nil {
			logger.Error("failed to upload drone image artifact", "err", err)
		}
	}

	go watchRadarGeo(ctx, radarEntityID, geo)

	tracks := make([]*simTrack, cfg.TrackCount)
	for i := range tracks {
		tracks[i] = randomTrack(radarEntityID, i, cfg)
	}
	nextSeq := len(tracks)

	grpcConn, err := builtin.BuiltinClientConn("playground")
	if err != nil {
		return err
	}
	defer func() { _ = grpcConn.Close() }()

	worldClient := pb.NewWorldServiceClient(grpcConn)

	ticker := time.NewTicker(time.Duration(cfg.UpdateIntervalMs) * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			expireTracks(context.Background(), worldClient, tracks)
			return ctx.Err()
		case <-ticker.C:
			stepAndPush(ctx, worldClient, tracks, &nextSeq, cfg, geo, blankingSectors, radarEntityID)
		}
	}
}

func watchRadarGeo(ctx context.Context, entityID string, geo *radarGeo) {
	grpcConn, err := builtin.BuiltinClientConn("playground")
	if err != nil {
		return
	}
	defer func() { _ = grpcConn.Close() }()
	client := pb.NewWorldServiceClient(grpcConn)

	stream, err := goclient.WatchEntitiesWithRetry(ctx, client, &pb.ListEntitiesRequest{
		Filter: &pb.EntityFilter{
			Id:        &entityID,
			Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)},
		},
	})
	if err != nil {
		return
	}

	for {
		event, err := stream.Recv()
		if err != nil {
			return
		}
		if event.Entity == nil || event.T != pb.EntityChange_EntityChangeUpdated {
			continue
		}
		if g := event.Entity.Geo; g != nil {
			geo.set(g.Latitude, g.Longitude, g.GetAltitude())
		}
	}
}

// --- Simulation logic ---

func randomTrack(radarEntityID string, seq int, cfg RadarConfig) *simTrack {
	tc := trackClasses[rand.IntN(len(trackClasses))]
	maxRange := cfg.RangeKM * 1000

	return &simTrack{
		id:       fmt.Sprintf("%s.track.%d", radarEntityID, seq),
		class:    tc,
		azimuth:  rand.Float64() * 360,
		rangeM:   200 + rand.Float64()*(maxRange-200),
		altM:     cfg.GroundLevel + tc.minAlt + rand.Float64()*(tc.maxAlt-tc.minAlt),
		speedMps: tc.minSpd + rand.Float64()*(tc.maxSpd-tc.minSpd),
		heading:  rand.Float64() * 360,
		score:    0.3 + rand.Float64()*0.7,
		rcs:      tc.minRCS + rand.Float64()*(tc.maxRCS-tc.minRCS),
	}
}

func stepAndPush(ctx context.Context, client pb.WorldServiceClient, tracks []*simTrack, nextSeq *int, cfg RadarConfig, geo *radarGeo, blankingSectors []BlankingSector, radarEntityID string) {
	maxRange := cfg.RangeKM * 1000
	dt := float64(cfg.UpdateIntervalMs) / 1000.0
	radarLat, radarLon, _ := geo.get()

	entities := make([]*pb.Entity, 0, len(tracks))

	for i, t := range tracks {
		// Wander heading
		t.heading = normalizeAngle(t.heading + (rand.Float64()-0.5)*10)

		headRad := t.heading * math.Pi / 180
		azRad := t.azimuth * math.Pi / 180

		// Current cartesian position relative to radar
		cx := t.rangeM * math.Sin(azRad)
		cy := t.rangeM * math.Cos(azRad)

		// Step
		cx += t.speedMps * dt * math.Sin(headRad)
		cy += t.speedMps * dt * math.Cos(headRad)

		t.rangeM = math.Sqrt(cx*cx + cy*cy)
		t.azimuth = normalizeAngle(math.Atan2(cx, cy) * 180 / math.Pi)

		// Altitude drift
		t.altM += (rand.Float64() - 0.5) * 2 * dt
		if t.altM < cfg.GroundLevel+t.class.minAlt {
			t.altM = cfg.GroundLevel + t.class.minAlt + 1
		}

		// Out of range: the track is lost, and a new target, a new track,
		// enters a while later
		if t.rangeM > maxRange || t.rangeM < 50 {
			_, _ = client.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: t.id})
			_, _ = client.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: t.id + ".history"})
			tracks[i] = randomTrack(radarEntityID, *nextSeq, cfg)
			*nextSeq++
			t = tracks[i]
			t.hidden = rand.Float64() * 30
			t.hiddenTotal = t.hidden
		}

		// Dropout: the target is there but not detected
		if t.hidden <= 0 && rand.Float64() < dropoutPerSec*dt {
			t.hidden = dropoutDuration()
			t.hiddenTotal = t.hidden
		}
		if t.hidden > 0 {
			t.hidden -= dt
			if t.hidden > 0 {
				continue
			}
			// regained: after an expiry, its trail starts anew
			if t.hiddenTotal > float64(cfg.UpdateIntervalMs)/1000*3+10 {
				t.history = nil
			}
		}

		// Blanking sector check — track exists but radar can't see it
		if inBlankingSector(t.azimuth, blankingSectors) {
			continue
		}

		// Classify based on altitude margin and speed thresholds
		classification, isAlarm := classify(t, cfg)

		// Only-alarms filter: suppress non-alarm tracks from output
		if cfg.OnlyAlarms && !isAlarm {
			continue
		}

		// Classification filter
		if !classificationVisible(classification, cfg) {
			continue
		}

		// Apply orientation offset for output bearing
		outputAz := normalizeAngle(t.azimuth + cfg.Orientation)
		lat, lon := offsetLatLon(radarLat, radarLon, outputAz, t.rangeM)
		eastV := t.speedMps * math.Sin(headRad)
		northV := t.speedMps * math.Cos(headRad)

		ttl := timestamppb.New(time.Now().Add(time.Duration(cfg.UpdateIntervalMs)*time.Millisecond*3 + 10*time.Second))
		// stale after three missed sweeps; kept (until ttl) for fusion and history
		stale := timestamppb.New(time.Now().Add(time.Duration(cfg.UpdateIntervalMs) * time.Millisecond * 3))

		trackComp := &pb.TrackComponent{
			Tracker: proto.String(radarEntityID),
		}

		if cfg.TrackHistory {
			t.history = append(t.history, &pb.PlanarPoint{
				Longitude: lon,
				Latitude:  lat,
				Altitude:  proto.Float64(t.altM),
			})
			if len(t.history) > maxHistoryPoints {
				t.history = t.history[len(t.history)-maxHistoryPoints:]
			}

			historyID := t.id + ".history"
			trackComp.History = proto.String(historyID)

			entities = append(entities, &pb.Entity{
				Id:      historyID,
				Routing: &pb.Routing{Channels: []*pb.Channel{{}}},
				Shape: &pb.GeoShapeComponent{
					Geometry: &pb.Geometry{
						Planar: &pb.PlanarGeometry{
							Plane: &pb.PlanarGeometry_Line{
								Line: &pb.PlanarRing{Points: t.history},
							},
						},
					},
				},
				Lifetime: &pb.Lifetime{Until: ttl},
			})
		}

		trackEntity := &pb.Entity{
			Id:      t.id,
			Label:   proto.String(classification),
			Routing: &pb.Routing{Channels: []*pb.Channel{{}}},
			Geo: &pb.GeoSpatialComponent{
				Longitude: lon,
				Latitude:  lat,
				Altitude:  proto.Float64(t.altM),
			},
			Kinematics: &pb.KinematicsComponent{
				VelocityEnu: &pb.KinematicsEnu{
					East:  proto.Float64(eastV),
					North: proto.Float64(northV),
					Up:    proto.Float64(0),
				},
			},
			Track: trackComp,
			Classification: &pb.ClassificationComponent{
				Taxonomy: []*pb.ClassificationTaxonomy{classificationTaxonomy(classification)},
			},
			Administrative: &pb.AdministrativeComponent{
				Images:  []string{radarEntityID + ".droneimage"},
				WidthM:  proto.Float32(t.class.widthM),
				HeightM: proto.Float32(t.class.heightM),
				LengthM: proto.Float32(t.class.depthM),
			},
			Lifetime: &pb.Lifetime{Stale: stale, Until: ttl},
		}
		entities = append(entities, trackEntity)
	}

	if len(entities) > 0 {
		_, _ = client.Push(ctx, &pb.EntityChangeRequest{
			Changes: entities,
		})
	}
}

// --- Classification logic ---

func classificationTaxonomy(classification string) *pb.ClassificationTaxonomy {
	switch classification {
	case "drone":
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Vehicle{
			Vehicle: &pb.VehicleTaxonomy{
				Unmanned: &pb.VehicleTaxonomyUnmanned{},
				Domain:   &pb.VehicleTaxonomy_Air{Air: &pb.VehicleTaxonomyAir{}},
			},
		}}
	case "suspected_drone":
		return &pb.ClassificationTaxonomy{
			Confidence: &pb.ClassificationConfidence{Pending: true},
			Kind: &pb.ClassificationTaxonomy_Vehicle{
				Vehicle: &pb.VehicleTaxonomy{
					Unmanned: &pb.VehicleTaxonomyUnmanned{},
					Domain:   &pb.VehicleTaxonomy_Air{Air: &pb.VehicleTaxonomyAir{}},
				},
			},
		}
	case "fixed_wing":
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Vehicle{
			Vehicle: &pb.VehicleTaxonomy{
				Domain: &pb.VehicleTaxonomy_Air{Air: &pb.VehicleTaxonomyAir{
					Kind: &pb.VehicleTaxonomyAir_FixedWing{FixedWing: &pb.VehicleTaxonomyAirFixedWing{}},
				}},
			},
		}}
	case "suspected_fixed_wing":
		return &pb.ClassificationTaxonomy{
			Confidence: &pb.ClassificationConfidence{Pending: true},
			Kind: &pb.ClassificationTaxonomy_Vehicle{
				Vehicle: &pb.VehicleTaxonomy{
					Domain: &pb.VehicleTaxonomy_Air{Air: &pb.VehicleTaxonomyAir{
						Kind: &pb.VehicleTaxonomyAir_FixedWing{FixedWing: &pb.VehicleTaxonomyAirFixedWing{}},
					}},
				},
			},
		}
	case "bird":
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Animal{
			Animal: &pb.AnimalTaxonomy{
				Kind: &pb.AnimalTaxonomy_Air{Air: &pb.AnimalTaxonomyAir{
					Bird: &pb.AnimalTaxonomyBird{},
				}},
			},
		}}
	case "vehicle":
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Vehicle{
			Vehicle: &pb.VehicleTaxonomy{
				Domain: &pb.VehicleTaxonomy_Land{Land: &pb.VehicleTaxonomyLand{}},
			},
		}}
	default:
		return &pb.ClassificationTaxonomy{}
	}
}

func classify(t *simTrack, cfg RadarConfig) (string, bool) {
	aboveGround := t.altM > cfg.GroundLevel+cfg.AltitudeMargin
	speedKmh := t.speedMps * 3.6
	maxDroneSpeed := cfg.MaxDroneSpeedKmh
	if maxDroneSpeed <= 0 {
		maxDroneSpeed = 30.0
	}

	if !aboveGround {
		return "vehicle", false
	}
	if speedKmh > maxDroneSpeed {
		if t.class.name == "drone" || t.class.name == "suspected_drone" {
			return "suspected_fixed_wing", false
		}
		return t.class.name, t.class.isAlarm
	}
	return t.class.name, t.class.isAlarm
}

func classificationVisible(classification string, cfg RadarConfig) bool {
	switch classification {
	case "drone":
		return cfg.ShowDrone
	case "suspected_drone":
		return cfg.ShowSuspected
	case "fixed_wing", "suspected_fixed_wing":
		return cfg.ShowFixedWing
	case "bird":
		return cfg.ShowBird
	case "vehicle":
		return cfg.ShowVehicle
	}
	return true
}

// --- Blanking sector geometry ---

func inBlankingSector(azimuth float64, sectors []BlankingSector) bool {
	for _, s := range sectors {
		if !s.Enabled || s.Span <= 0 {
			continue
		}
		half := s.Span / 2
		start := normalizeAngle(s.Angle - half)
		end := normalizeAngle(s.Angle + half)

		if start < end {
			if azimuth >= start && azimuth <= end {
				return true
			}
		} else {
			// wraps around 0/360
			if azimuth >= start || azimuth <= end {
				return true
			}
		}
	}
	return false
}

func normalizeAngle(a float64) float64 {
	a = math.Mod(a, 360)
	if a < 0 {
		a += 360
	}
	return a
}

func offsetLatLon(lat, lon, bearingDeg, distM float64) (float64, float64) {
	const R = 6371000.0
	latR := lat * math.Pi / 180
	lonR := lon * math.Pi / 180
	brng := bearingDeg * math.Pi / 180
	d := distM / R

	newLat := math.Asin(math.Sin(latR)*math.Cos(d) + math.Cos(latR)*math.Sin(d)*math.Cos(brng))
	newLon := lonR + math.Atan2(math.Sin(brng)*math.Sin(d)*math.Cos(latR), math.Cos(d)-math.Sin(latR)*math.Sin(newLat))

	return newLat * 180 / math.Pi, newLon * 180 / math.Pi
}

func expireTracks(ctx context.Context, client pb.WorldServiceClient, tracks []*simTrack) {
	var wg sync.WaitGroup
	for _, t := range tracks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = client.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: t.id})
			_, _ = client.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: t.id + ".history"})
		}()
	}
	wg.Wait()
}

// --- Coverage shape ---

const arcSegments = 32

// buildRadarCoverage creates LocalShapeComponent entities representing the
// radar's detection area. Without blanking sectors it's a full circle.
// With blanking sectors enabled the circle is split into wedge-shaped arcs
// that skip the blanked azimuth ranges.
func buildRadarCoverage(radarEntityID string, cfg RadarConfig, sectors []BlankingSector) ([]*pb.Entity, []string) {
	rangeM := cfg.RangeKM * 1000

	// Collect enabled blanking intervals as [startDeg, endDeg) pairs.
	var blanks []arc
	for _, s := range sectors {
		if !s.Enabled || s.Span <= 0 {
			continue
		}
		half := s.Span / 2
		blanks = append(blanks, arc{
			start: normalizeAngle(s.Angle - half),
			end:   normalizeAngle(s.Angle + half),
		})
	}

	// No blanking: simple circle.
	if len(blanks) == 0 {
		id := radarEntityID + ".coverage.0"
		return []*pb.Entity{{
			Id: id,
			LocalShape: &pb.LocalShapeComponent{
				RelativeTo: radarEntityID,
				Geometry: &pb.LocalGeometry{
					Shape: &pb.LocalGeometry_Circle{
						Circle: &pb.LocalCircle{
							Center:  &pb.LocalPoint{},
							RadiusM: rangeM,
						},
					},
				},
			},
		}}, []string{id}
	}

	// With blanking: split into visible arc wedges.
	arcs := visibleArcs(blanks)

	var entities []*pb.Entity
	var ids []string

	for i, arc := range arcs {
		id := fmt.Sprintf("%s.coverage.%d", radarEntityID, i)
		ids = append(ids, id)
		entities = append(entities, &pb.Entity{
			Id: id,
			LocalShape: &pb.LocalShapeComponent{
				RelativeTo: radarEntityID,
				Geometry: &pb.LocalGeometry{
					Shape: &pb.LocalGeometry_Polygon{
						Polygon: buildArcWedge(arc.start, arc.end, rangeM),
					},
				},
			},
		})
	}

	return entities, ids
}

type arc struct{ start, end float64 } // degrees, clockwise from north

// visibleArcs returns the visible (non-blanked) arc segments of a full circle.
// blanks are the blanking intervals. If none, returns a single full-circle arc.
func visibleArcs(blanks []arc) []arc {
	if len(blanks) == 0 {
		return []arc{{0, 360}}
	}

	// Mark blanked degrees on a 0-360 number line.
	// Expand wrap-around intervals into two.
	type edge struct {
		angle float64
		open  bool // true = start of blank, false = end of blank
	}
	var edges []edge
	for _, b := range blanks {
		if b.start < b.end {
			edges = append(edges, edge{b.start, true}, edge{b.end, false})
		} else {
			// wraps around 0
			edges = append(edges, edge{0, true}, edge{b.end, false})
			edges = append(edges, edge{b.start, true}, edge{360, false})
		}
	}

	// Sort edges by angle
	for i := 1; i < len(edges); i++ {
		for j := i; j > 0 && edges[j].angle < edges[j-1].angle; j-- {
			edges[j], edges[j-1] = edges[j-1], edges[j]
		}
	}

	// Sweep and collect visible gaps
	var result []arc
	depth := 0
	cursor := 0.0

	for _, e := range edges {
		if e.open {
			if depth == 0 && e.angle > cursor {
				result = append(result, arc{cursor, e.angle})
			}
			depth++
		} else {
			depth--
			if depth == 0 {
				cursor = e.angle
			}
		}
	}
	// Trailing visible segment
	if depth == 0 && cursor < 360 {
		result = append(result, arc{cursor, 360})
	}

	// Merge first and last if they meet at 0/360
	if len(result) > 1 && result[0].start == 0 && result[len(result)-1].end == 360 {
		result[len(result)-1].end = result[0].end + 360
		result = result[1:]
	}

	return result
}

// buildArcWedge creates a polygon wedge from the origin spanning startDeg to
// endDeg (clockwise from north) at the given radius.
func buildArcWedge(startDeg, endDeg, radiusM float64) *pb.LocalPolygon {
	span := endDeg - startDeg
	if span <= 0 {
		span += 360
	}

	// Number of segments proportional to span
	nSeg := int(math.Ceil(float64(arcSegments) * span / 360))
	if nSeg < 2 {
		nSeg = 2
	}

	points := make([]*pb.LocalPoint, 0, nSeg+3)
	points = append(points, &pb.LocalPoint{EastM: 0, NorthM: 0})

	for i := 0; i <= nSeg; i++ {
		deg := startDeg + span*float64(i)/float64(nSeg)
		rad := deg * math.Pi / 180
		points = append(points, &pb.LocalPoint{
			EastM:  radiusM * math.Sin(rad),
			NorthM: radiusM * math.Cos(rad),
		})
	}

	points = append(points, &pb.LocalPoint{EastM: 0, NorthM: 0})

	return &pb.LocalPolygon{
		Outer: &pb.LocalRing{Points: points},
	}
}

// --- Radar config schema ---

func radarSchema() *structpb.Struct {
	s, _ := structpb.NewStruct(map[string]any{
		"type": "object",
		"ui:groups": []any{
			map[string]any{"key": "radar", "title": "Radar"},
			map[string]any{"key": "classification", "title": "Classification"},
			map[string]any{"key": "filter", "title": "Track Filters"},
			map[string]any{"key": "simulation", "title": "Simulation"},
			map[string]any{"key": "blanking", "title": "Blanking Sectors", "collapsed": true},
		},
		"properties": map[string]any{
			"ground_level": map[string]any{
				"type": "number", "title": "Ground Level",
				"description": "Terrain elevation. Tracks below this are classified differently.",
				"default":     5.0, "ui:unit": "m", "ui:group": "radar", "ui:order": 0,
			},
			"range_km": map[string]any{
				"type": "number", "title": "Range",
				"description": "Maximum detection range",
				"default":     5.0, "minimum": 0.5, "maximum": 100.0,
				"ui:unit": "km", "ui:group": "radar", "ui:order": 1,
			},
			"orientation": map[string]any{
				"type": "number", "title": "Orientation",
				"description": "North offset. Rotates all track bearings by this angle.",
				"default":     0, "minimum": 0, "maximum": 360,
				"ui:unit": "°", "ui:group": "radar", "ui:order": 2,
			},
			"altitude_margin": map[string]any{
				"type": "number", "title": "Altitude Margin",
				"description": "Height above ground level below which targets are classified as ground vehicles.",
				"default":     5.0, "minimum": 0, "maximum": 50,
				"ui:unit": "m", "ui:group": "classification", "ui:order": 0,
			},
			"max_drone_speed_kmh": map[string]any{
				"type": "number", "title": "Max Drone Speed",
				"description": "Speed threshold. Aerial targets faster than this are classified as fixed-wing.",
				"default":     30.0, "minimum": 1, "maximum": 200,
				"ui:unit": "km/h", "ui:group": "classification", "ui:order": 1,
			},
			"track_history": map[string]any{
				"type": "boolean", "title": "Track History",
				"description": "Show track trail lines.",
				"default":     true,
				"ui:group":    "radar", "ui:order": 3,
			},
			"only_alarms": map[string]any{
				"type": "boolean", "title": "Only Alarms",
				"description": "When enabled, only output tracks that trigger an alarm (drones).",
				"default":     false,
				"ui:group":    "filter", "ui:order": 0,
			},
			"show_drone": map[string]any{
				"type": "boolean", "title": "Show Drones",
				"default": true, "ui:group": "filter", "ui:order": 1,
			},
			"show_suspected": map[string]any{
				"type": "boolean", "title": "Show Suspected Drones",
				"default": true, "ui:group": "filter", "ui:order": 2,
			},
			"show_fixed_wing": map[string]any{
				"type": "boolean", "title": "Show Fixed Wing",
				"default": true, "ui:group": "filter", "ui:order": 3,
			},
			"show_bird": map[string]any{
				"type": "boolean", "title": "Show Birds",
				"default": true, "ui:group": "filter", "ui:order": 4,
			},
			"show_vehicle": map[string]any{
				"type": "boolean", "title": "Show Vehicles",
				"default": true, "ui:group": "filter", "ui:order": 5,
			},
			"track_count": map[string]any{
				"type": "number", "title": "Track Count",
				"description": "Number of simultaneous simulated targets",
				"default":     8, "minimum": 1, "maximum": 50,
				"ui:group": "simulation", "ui:order": 1,
			},
			"update_interval_ms": map[string]any{
				"type": "number", "title": "Update Interval",
				"default": 1000, "minimum": 200, "maximum": 10000,
				"ui:unit": "ms", "ui:group": "simulation", "ui:order": 2,
			},
			"blanking_1_enabled": map[string]any{
				"type": "boolean", "title": "Sector 1 Enabled", "default": false,
				"ui:group": "blanking", "ui:order": 0,
			},
			"blanking_1_angle": map[string]any{
				"type": "number", "title": "Sector 1 Angle",
				"minimum": 0, "maximum": 360, "ui:unit": "°",
				"ui:group": "blanking", "ui:order": 1,
			},
			"blanking_1_span": map[string]any{
				"type": "number", "title": "Sector 1 Span",
				"minimum": 0, "maximum": 360, "ui:unit": "°",
				"ui:group": "blanking", "ui:order": 2,
			},
			"blanking_2_enabled": map[string]any{
				"type": "boolean", "title": "Sector 2 Enabled", "default": false,
				"ui:group": "blanking", "ui:order": 3,
			},
			"blanking_2_angle": map[string]any{
				"type": "number", "title": "Sector 2 Angle",
				"minimum": 0, "maximum": 360, "ui:unit": "°",
				"ui:group": "blanking", "ui:order": 4,
			},
			"blanking_2_span": map[string]any{
				"type": "number", "title": "Sector 2 Span",
				"minimum": 0, "maximum": 360, "ui:unit": "°",
				"ui:group": "blanking", "ui:order": 5,
			},
		},
	})
	return s
}
