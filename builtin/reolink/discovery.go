package reolink

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/builtin/netscan"
	"github.com/projectqai/hydris/goclient"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

func isReolinkVendor(vendor string) bool {
	return strings.Contains(strings.ToLower(vendor), "reolink")
}

func watchNetscanForCameras(ctx context.Context, logger *slog.Logger) {
	grpcConn, err := builtin.BuiltinClientConn("reolink")
	if err != nil {
		logger.Error("netscan watcher: failed to connect", "error", err)
		return
	}
	defer func() { _ = grpcConn.Close() }()

	client := pb.NewWorldServiceClient(grpcConn)

	stream, err := goclient.WatchEntitiesWithRetry(ctx, client, &pb.ListEntitiesRequest{
		Filter: &pb.EntityFilter{
			Component: []uint32{50},
		},
	})
	if err != nil {
		logger.Error("netscan watcher: failed to watch", "error", err)
		return
	}

	known := make(map[string]string)

	defer withdrawUnconfigured(client, known)

	for {
		event, err := stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Error("netscan watcher: stream error", "error", err)
			return
		}

		if event.Entity == nil {
			continue
		}

		entity := event.Entity

		if entity.Controller != nil && entity.Controller.GetId() == controllerName {
			continue
		}

		switch event.T {
		case pb.EntityChange_EntityChangeUpdated:
			if entity.Lifetime != nil && entity.Lifetime.Until != nil &&
				!entity.Lifetime.Until.AsTime().After(time.Now()) {
				continue
			}

			if entity.Device == nil || entity.Device.Ethernet == nil {
				continue
			}
			if !isReolinkVendor(entity.Device.Ethernet.GetVendor()) {
				continue
			}

			if _, exists := known[entity.Id]; exists {
				continue
			}

			ip := ""
			if entity.Device.Ip != nil {
				ip = entity.Device.Ip.GetHost()
			}
			if ip == "" {
				continue
			}

			mac := strings.ReplaceAll(entity.Device.Ethernet.GetMacAddress(), ":", "")
			if mac == "" {
				mac = strings.ReplaceAll(ip, ".", "_")
			}
			childEntityID := controllerName + ".device." + mac
			logger.Info("Reolink camera found via netscan",
				"entityID", entity.Id,
				"ip", ip,
			)

			label := "Reolink Camera " + ip
			if entity.Label != nil && *entity.Label != "" {
				label = *entity.Label
			}

			if _, err := client.Push(ctx, &pb.EntityChangeRequest{
				Changes: []*pb.Entity{{
					Id:    childEntityID,
					Label: proto.String(label),
					Controller: &pb.Controller{
						Id: proto.String(controllerName),
					},
					Device: &pb.DeviceComponent{
						Parent:      proto.String(controllerName + ".service"),
						Composition: []string{entity.Id},
						Class:       proto.String("camera"),
						Category:    proto.String("Cameras"),
						State:       pb.DeviceState_DeviceStatePending,
						Ip: &pb.IpDevice{
							Host: proto.String(ip),
						},
					},
					Classification: &pb.ClassificationComponent{
						Taxonomy: []*pb.ClassificationTaxonomy{cameraTaxonomy()},
					},
				}},
			}); err != nil {
				logger.Error("failed to push reolink device", "entityID", entity.Id, "error", err)
				continue
			}

			known[entity.Id] = childEntityID

		case pb.EntityChange_EntityChangeUnobserved, pb.EntityChange_EntityChangeExpired:
			if _, exists := known[entity.Id]; exists {
				logger.Info("netscan device gone, forgetting mapping",
					"netscanEntity", entity.Id,
					"reolinkEntity", known[entity.Id],
				)
				delete(known, entity.Id)
			}
		}
	}
}

// Candidates that could not be reached for fingerprinting are retried with
// exponential backoff.
const (
	discoveryRetryTick = 15 * time.Second
	discoveryRetryMin  = 30 * time.Second
	discoveryRetryMax  = 10 * time.Minute
)

type pendingProbe struct {
	entity *pb.Entity
	next   time.Time
	delay  time.Duration
}

func watchDiscoveredCameras(ctx context.Context, logger *slog.Logger) {
	grpcConn, err := builtin.BuiltinClientConn("reolink")
	if err != nil {
		logger.Error("discovery watcher: failed to connect", "error", err)
		return
	}
	defer func() { _ = grpcConn.Close() }()

	client := pb.NewWorldServiceClient(grpcConn)

	stream, err := goclient.WatchEntitiesWithRetry(ctx, client, &pb.ListEntitiesRequest{
		Filter: &pb.EntityFilter{
			Component: []uint32{50},
		},
	})
	if err != nil {
		logger.Error("discovery watcher: failed to watch", "error", err)
		return
	}

	known := make(map[string]string)
	// pending holds candidates whose probe failed; retried periodically.
	pending := make(map[string]*pendingProbe)

	defer withdrawUnconfigured(client, known)

	events := make(chan *pb.EntityChangeEvent)
	go func() {
		defer close(events)
		for {
			event, err := stream.Recv()
			if err != nil {
				if ctx.Err() == nil {
					logger.Error("discovery watcher: stream error", "error", err)
				}
				return
			}
			select {
			case events <- event:
			case <-ctx.Done():
				return
			}
		}
	}()

	ticker := time.NewTicker(discoveryRetryTick)
	defer ticker.Stop()

	try := func(entity *pb.Entity) {
		childID, err := probeDiscoveredCamera(ctx, client, entity)
		if err != nil {
			p, already := pending[entity.Id]
			if !already {
				logger.Debug("discovery: device unreachable, will retry",
					"entityID", entity.Id, "error", err)
				p = &pendingProbe{delay: discoveryRetryMin}
				pending[entity.Id] = p
			} else {
				p.delay = min(p.delay*2, discoveryRetryMax)
			}
			p.entity = entity
			p.next = time.Now().Add(p.delay)
			return
		}
		delete(pending, entity.Id)
		if childID == "" {
			return // reachable but not Reolink
		}
		logger.Info("Reolink camera found via discovery", "entityID", entity.Id, "child", childID)
		known[entity.Id] = childID
	}

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			now := time.Now()
			for _, p := range pending {
				if ctx.Err() != nil {
					return
				}
				if now.Before(p.next) {
					continue
				}
				try(p.entity)
			}

		case event, ok := <-events:
			if !ok {
				return
			}
			if event.Entity == nil {
				continue
			}
			entity := event.Entity

			if entity.Controller != nil && entity.Controller.GetId() == controllerName {
				continue
			}

			switch event.T {
			case pb.EntityChange_EntityChangeUpdated:
				if entity.Lifetime != nil && entity.Lifetime.Until != nil &&
					!entity.Lifetime.Until.AsTime().After(time.Now()) {
					continue
				}
				if entity.Device == nil || entity.Device.Ip == nil || entity.Device.Ip.GetHost() == "" {
					continue
				}
				if _, exists := known[entity.Id]; exists {
					continue
				}
				// Skip if already identified as non-Reolink via MAC vendor.
				if entity.Device.Ethernet != nil && entity.Device.Ethernet.GetVendor() != "" &&
					!isReolinkVendor(entity.Device.Ethernet.GetVendor()) {
					delete(pending, entity.Id)
					continue
				}
				// Already waiting for a retry: refresh the entity, keep backoff.
				if p, ok := pending[entity.Id]; ok {
					p.entity = entity
					continue
				}
				try(entity)

			case pb.EntityChange_EntityChangeUnobserved, pb.EntityChange_EntityChangeExpired:
				delete(pending, entity.Id)
				if _, exists := known[entity.Id]; exists {
					logger.Info("discovered device gone, forgetting mapping",
						"discoveredEntity", entity.Id,
						"reolinkEntity", known[entity.Id],
					)
					delete(known, entity.Id)
				}
			}
		}
	}
}

// probeDiscoveredCamera fingerprints the discovered device (no credentials
// needed) and, if it speaks the Reolink API, pushes an unconfigured
// reolink.device child for it. It returns the child ID, "" if the device
// answered but is not Reolink, or an error if it was unreachable and the
// probe should be retried later.
func probeDiscoveredCamera(ctx context.Context, client pb.WorldServiceClient, entity *pb.Entity) (string, error) {
	ip := entity.Device.Ip.GetHost()

	isReolink, err := fingerprintReolink(ip)
	if err != nil {
		return "", err
	}
	if !isReolink {
		return "", nil
	}

	mac := ""
	if entity.Device.Ethernet != nil {
		mac = strings.ReplaceAll(strings.ToLower(entity.Device.Ethernet.GetMacAddress()), ":", "")
	}
	if mac == "" {
		mac = netscan.LookupMAC(ip)
	}
	name := mac
	if name == "" {
		name = strings.ReplaceAll(ip, ".", "_")
	}
	childEntityID := controllerName + ".device." + name

	if _, err := client.Push(ctx, &pb.EntityChangeRequest{
		Changes: []*pb.Entity{{
			Id:    childEntityID,
			Label: proto.String("Reolink Camera " + ip),
			Controller: &pb.Controller{
				Id: proto.String(controllerName),
			},
			Device: &pb.DeviceComponent{
				Parent:      proto.String(controllerName + ".service"),
				Composition: []string{entity.Id},
				Class:       proto.String("camera"),
				Category:    proto.String("Cameras"),
				State:       pb.DeviceState_DeviceStatePending,
				Ip: &pb.IpDevice{
					Host: proto.String(ip),
				},
			},
			Classification: &pb.ClassificationComponent{
				Taxonomy: []*pb.ClassificationTaxonomy{cameraTaxonomy()},
			},
		}},
	}); err != nil {
		return "", fmt.Errorf("push reolink device: %w", err)
	}
	return childEntityID, nil
}

// cameraTaxonomy marks a fingerprinted Reolink device as an EO sensor, so it
// gets a symbol and shows up as an asset even before it is configured.
func cameraTaxonomy() *pb.ClassificationTaxonomy {
	return &pb.ClassificationTaxonomy{
		Kind: &pb.ClassificationTaxonomy_Equipment{Equipment: &pb.EquipmentTaxonomy{
			Sensor: &pb.EquipmentTaxonomySensor{Kind: &pb.EquipmentTaxonomySensor_ElectroOptical{ElectroOptical: &pb.EquipmentTaxonomySensorElectroOptical{}}},
		}},
	}
}

// withdrawUnconfigured expires the discovered cameras that the user never
// configured, so turning discovery off (or stopping the controller) withdraws
// the offers. Configured cameras are the user's and are kept.
func withdrawUnconfigured(client pb.WorldServiceClient, known map[string]string) {
	for _, childID := range known {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		resp, err := client.GetEntity(ctx, &pb.GetEntityRequest{Id: childID})
		if err == nil && resp.GetEntity().GetConfig() == nil {
			_, _ = client.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: childID})
		}
		cancel()
	}
}
