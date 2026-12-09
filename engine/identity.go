package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/projectqai/hydris/builtin/plugins"
	"github.com/projectqai/hydris/engine/meta"
	"github.com/projectqai/hydris/pkg/version"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// This file owns the node's stable identity: the hardware-derived node ID, the
// node device entity, and the long-lived TLS keypair used to serve HTTPS and to
// present a client certificate for federation.

// nodeSymbol is the map symbol of the node entity.
const nodeSymbol = "SFGPUCI--------"

// HostnameOverride replaces os.Hostname() as the node's reported hostname.
// Android always returns "localhost", so Kotlin sets the device name instead.
var HostnameOverride string

// Hostname returns the platform override when set, otherwise os.Hostname().
func Hostname() string {
	if HostnameOverride != "" {
		return HostnameOverride
	}
	h, _ := os.Hostname()
	return h
}

// nodeTLSFingerprint returns the hex SHA-256 of the node's TLS leaf cert, or
// "" when the TLS identity is not loaded yet.
func nodeTLSFingerprint() string {
	if NodeTLSCert == nil || len(NodeTLSCert.Certificate) == 0 {
		return ""
	}
	sum := sha256.Sum256(NodeTLSCert.Certificate[0])
	return hex.EncodeToString(sum[:])
}

// StampNodeTLSFingerprint records the node's TLS fingerprint on the node
// entity; on first boot the certificate is generated after InitNodeIdentity.
func (s *WorldServer) StampNodeTLSFingerprint() {
	fp := nodeTLSFingerprint()
	if fp == "" {
		return
	}
	s.l.Lock()
	defer s.l.Unlock()
	s.updateNodeDeviceLocked(func(node *pb.NodeDevice) bool {
		if node.GetMtlsIdentity() == fp {
			return false
		}
		node.MtlsIdentity = &fp
		return true
	})
}

// updateNodeDeviceLocked changes the node's NodeDevice on a copy of the node
// in head and swaps it in. Pushes onto the node, such as its position, replace
// the entity in head, so s.nodeEntity may no longer be the current one.
// change reports whether it changed anything. Caller holds s.l.
func (s *WorldServer) updateNodeDeviceLocked(change func(*pb.NodeDevice) bool) {
	if s.nodeEntity == nil {
		return
	}
	id := s.nodeEntity.Id
	es, ok := s.head[id]
	if !ok || es.entity.GetDevice().GetNode() == nil {
		return
	}
	updated := proto.Clone(es.entity).(*pb.Entity)
	if !change(updated.Device.Node) {
		return
	}
	es.entity = updated
	s.headView[id] = updated
	s.bus.Dirty(context.Background(), id, updated, pb.EntityChange_EntityChangeUpdated)
}

// hardwareNodeID derives a stable node identifier from hardware characteristics.
// It tries /etc/machine-id first, then falls back to hashing MAC addresses,
// then to a random ID as a last resort.
func hardwareNodeID() string {
	// Try /etc/machine-id (Linux, systemd-based)
	if mid, err := os.ReadFile("/etc/machine-id"); err == nil {
		id := strings.TrimSpace(string(mid))
		if len(id) >= 16 {
			return id[:16]
		}
	}

	// Fallback: hash MAC addresses of network interfaces
	ifaces, err := net.Interfaces()
	if err == nil {
		var macs []string
		for _, iface := range ifaces {
			mac := iface.HardwareAddr.String()
			if mac != "" {
				macs = append(macs, mac)
			}
		}
		slices.Sort(macs)
		if len(macs) > 0 {
			h := sha256.Sum256([]byte(strings.Join(macs, ",")))
			return hex.EncodeToString(h[:16])
		}
	}

	// Last resort: random
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("failed to generate node identity: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// InitNodeIdentity finds or creates a stable node identity.
// It looks for an existing entity with a DeviceComponent containing a NodeDevice.
// If none is found, it derives one from hardware MAC addresses.
func (s *WorldServer) InitNodeIdentity() {
	s.l.Lock()
	defer s.l.Unlock()

	// Look for an existing node device entity
	for _, es := range s.head {
		e := es.entity
		if e.Device != nil && e.Device.Node != nil && strings.HasPrefix(e.Id, "node.") {
			s.nodeID = strings.TrimPrefix(e.Id, "node.")
			s.nodeEntity = e
			s.fillNodeDeviceInfo(e.Device.Node)
			s.keepNodeEntity(es)
			if s.chatTransformer != nil {
				s.chatTransformer.SetNodeEntityID(s.nodeEntity.Id)
			}
			slog.Info("using existing node identity", "nodeID", s.nodeID, "entityID", e.Id)
			s.checkForUpdate()
			return
		}
	}

	s.nodeID = hardwareNodeID()

	hostname := Hostname()
	numCPU := uint32(runtime.NumCPU())

	node := &pb.NodeDevice{
		Hostname: &hostname,
		NumCpu:   &numCPU,
	}
	s.fillNodeDeviceInfo(node)

	nodeEntityID := "node." + s.nodeID
	s.nodeEntity = &pb.Entity{
		Id:     nodeEntityID,
		Label:  &hostname,
		Symbol: &pb.SymbolComponent{MilStd2525C: nodeSymbol},
		Device: &pb.DeviceComponent{
			Category: proto.String("Network"),
			State:    pb.DeviceState_DeviceStateActive,
			Node:     node,
		},
		Controller: &pb.Controller{
			Node:   &s.nodeID,
			Origin: &nodeEntityID,
		},
		Lifetime: &pb.Lifetime{From: timestamppb.Now()},
	}
	s.nodeEntity.Lifetime.Fresh = s.nodeEntity.Lifetime.From

	// Every component needs its lifetime recorded: the first push onto the node
	// would otherwise take them for generated ones, which are not persisted.
	s.initEntityFrom(s.nodeEntity, meta.Component{})
	s.bus.Dirty(context.Background(), s.nodeEntity.Id, s.nodeEntity, pb.EntityChange_EntityChangeUpdated)

	slog.Info("created new node identity", "nodeID", s.nodeID, "entityID", s.nodeEntity.Id)

	if s.chatTransformer != nil {
		s.chatTransformer.SetNodeEntityID(s.nodeEntity.Id)
	}

	s.checkForUpdate()
}

// keepNodeEntity repairs a node loaded from the world file: its device and
// symbol are permanent, so that the node outlives expiring components pushed
// onto it, such as its position, and stays an asset. An entity goes when all
// its components with a lifetime have lapsed. Caller holds s.l.
func (s *WorldServer) keepNodeEntity(es *entityState) {
	if es.entity.Symbol == nil {
		es.entity.Symbol = &pb.SymbolComponent{MilStd2525C: nodeSymbol}
	}
	if es.lifetimes == nil {
		es.lifetimes = make(map[int32]meta.Component)
	}
	now := time.Now()
	for _, component := range []pb.EntityComponent{pb.EntityComponent_EntityComponentDevice, pb.EntityComponent_EntityComponentSymbol} {
		protoNum := int32(component)
		if cm, ok := es.lifetimes[protoNum]; ok && !cm.NoLifetime && !cm.Generated && cm.Until.IsZero() {
			continue
		}
		es.lifetimes[protoNum] = meta.Component{Fresh: now, WrittenAt: now}
	}
}

// SetNodeID overrides the node identity. Used in tests to simulate distinct
// nodes on the same machine. Must be called after InitNodeIdentity.
func (s *WorldServer) SetNodeID(id string) {
	s.l.Lock()
	defer s.l.Unlock()
	s.nodeID = id
	if s.nodeEntity != nil && s.nodeEntity.Controller != nil {
		s.nodeEntity.Controller.Node = &s.nodeID
	}
}

// fillNodeDeviceInfo overwrites the runtime-derived fields of a NodeDevice
// with current values. Called both for freshly created and persisted nodes
// so that version info is always up to date.
func (s *WorldServer) fillNodeDeviceInfo(n *pb.NodeDevice) {
	// Refresh facts that may be stale in persisted worlds (e.g. "localhost").
	if h := Hostname(); h != "" {
		n.Hostname = &h
	}
	if fp := nodeTLSFingerprint(); fp != "" {
		n.MtlsIdentity = &fp
	}
	n.Os = strPtr(runtime.GOOS)
	n.Arch = strPtr(runtime.GOARCH)
	n.HydrisVersion = strPtr(version.Version)
	n.HydrisUpdateAvailable = nil // clear stale value; checkForUpdate will re-set if needed
	if v := osVersion(); v != "" {
		n.OsVersion = &v
	}
}

// checkForUpdate fetches the plugin registry index in the background and
// sets hydris_update_available on the node entity when a newer version exists.
func (s *WorldServer) checkForUpdate() {
	if version.Version == "dev" {
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		idx, err := plugins.FetchIndex(ctx)
		if err != nil {
			slog.Debug("update check: failed to fetch index", "error", err)
			return
		}
		if idx.HydrisVersion == "" {
			return
		}
		if version.IsNewerVersion(idx.HydrisVersion) {
			s.l.Lock()
			s.updateNodeDeviceLocked(func(node *pb.NodeDevice) bool {
				node.HydrisUpdateAvailable = &idx.HydrisVersion
				return true
			})
			s.l.Unlock()
			slog.Info("hydris update available", "current", version.Version, "latest", idx.HydrisVersion)
		}
	}()
}

func strPtr(s string) *string { return &s }

// colonHex renders bytes as colon-separated lowercase hex (e.g. "a1:b2:c3"),
// the conventional display form for certificate fingerprints.
func colonHex(b []byte) string {
	parts := make([]string, len(b))
	for i, v := range b {
		parts[i] = fmt.Sprintf("%02x", v)
	}
	return strings.Join(parts, ":")
}
