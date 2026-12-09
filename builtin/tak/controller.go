package view

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/builtin/controller"
	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/pkg/cot"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

var (
	verbose     bool
	clientCount atomic.Int32
)

// handleConn runs bidirectional CoT streaming on a TCP connection.
// It reads inbound CoT from the remote side (parsing and pushing to Hydris)
// and writes outbound entity changes as CoT XML.
//
// local says the peer is a TAK client on this device (a loopback client of
// our server): its self report is then the local node's, see identity.go.
// selfPosition says that self report also sets the node's position, see
// selfposition.go.
func handleConn(ctx context.Context, conn net.Conn, logger *slog.Logger, trackerID string, local, selfPosition bool) {
	// Every way out closes the link: a peer left on a socket nobody reads or
	// writes sees a server that is up and silent, and never reconnects.
	defer func() { _ = conn.Close() }()
	clientID := clientCount.Add(1)
	logger.Info("Connection active", "clientID", clientID, "remoteAddr", conn.RemoteAddr())

	defer func() {
		clientCount.Add(-1)
		logger.Info("Connection closed", "clientID", clientID)
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	grpcConn, err := builtin.BuiltinClientConn("tak")
	if err != nil {
		logger.Error("gRPC connection failed", "clientID", clientID, "error", err)
		return
	}
	defer func() { _ = grpcConn.Close() }()

	client := pb.NewWorldServiceClient(grpcConn)

	var nodeID string
	if local {
		resp, err := client.GetLocalNode(ctx, &pb.GetLocalNodeRequest{})
		if err != nil {
			logger.Error("Get local node failed", "clientID", clientID, "error", err)
			return
		}
		nodeID = resp.GetEntity().GetId()
	}

	// Read incoming CoT from remote side
	go func() {
		defer cancel()
		reader := bufio.NewReader(conn)
		buffer := make([]byte, 8192)
		var split cotSplitter
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			n, err := reader.Read(buffer)
			if err != nil {
				logger.Error("Read error", "clientID", clientID, "error", err)
				return
			}
			logger.Debug("Received bytes", "clientID", clientID, "bytes", n)
			for _, msg := range split.feed(buffer[:n]) {
				if verbose {
					logger.Debug("RAW STRING", "clientID", clientID, "data", string(msg))
				}

				data := string(msg)

				if strings.Contains(data, `type="t-x-c-t"`) {
					logger.Debug("Detected ping, sending pong", "clientID", clientID)
					if _, err := conn.Write(msg); err != nil {
						logger.Error("Pong write error", "clientID", clientID, "error", err)
						return
					}
				}

				if cot.IsChatCoT(data) {
					entity, err := cot.CoTChatToEntity(msg, "tak", trackerID)
					if err != nil {
						logger.Error("Error parsing GeoChat CoT", "clientID", clientID, "error", err)
					} else if entity != nil {
						entity.Routing = &pb.Routing{Channels: []*pb.Channel{{}}}
						entity.Id = fmt.Sprintf("tak.%s", entity.Id)
						if entity.Chat.Sender != nil {
							entity.Chat.Sender = proto.String(localTAK.fromTAK(*entity.Chat.Sender))
						}
						if entity.Chat.To != nil {
							entity.Chat.To = proto.String(localTAK.fromTAK(*entity.Chat.To))
						}

						if _, err := client.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{entity}}); err != nil {
							logger.Error("Error pushing chat to Hydris", "clientID", clientID, "error", err)
						} else {
							logger.Info("Pushed chat entity", "clientID", clientID, "entityID", entity.Id)
						}
					}
				}

				if strings.HasPrefix(cot.EventType(data), "a-") {
					entity, err := cot.CoTToEntity(msg, "tak", trackerID)
					if err != nil {
						logger.Error("Error parsing CoT", "clientID", clientID, "error", err)
					} else if local && isSelfReport(data) {
						// the phone itself, already the local node
						if localTAK.learn(entity.Id, nodeID) {
							logger.Info("Mapped local TAK client to node", "uid", entity.Id, "node", nodeID)
							// it may have been a track of its own before
							_, _ = client.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: "tak." + entity.Id})
						}
						if selfPosition {
							if pos := selfPositionEntity(nodeID, msg, time.Now()); pos != nil {
								if _, err := client.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{pos}}); err != nil {
									logger.Error("Error pushing self position", "clientID", clientID, "error", err)
								}
							}
						}
					} else {
						entity.Routing = &pb.Routing{Channels: []*pb.Channel{{}}}
						entity.Id = fmt.Sprintf("tak.%s", entity.Id)
						cot.SetControllerOrigin(entity, trackerID)
						logger.Debug("Parsed entity", "clientID", clientID, "id", entity.Id,
							"callsign", *entity.Label, "lat", entity.Geo.Latitude, "lon", entity.Geo.Longitude)

						if _, err := client.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{entity}}); err != nil {
							logger.Error("Error pushing to Hydris", "clientID", clientID, "error", err)
						} else {
							logger.Info("Pushed entity", "clientID", clientID, "entityID", entity.Id)
						}
					}
				}
			}
		}
	}()

	// Write outbound entity changes as CoT XML
	stream, err := goclient.WatchEntitiesWithRetry(ctx, client, &pb.ListEntitiesRequest{})
	if err != nil {
		logger.Error("WatchEntities failed", "clientID", clientID, "error", err)
		return
	}

	writer := bufio.NewWriter(conn)
	sentCount := 0
	connectedAt := time.Now()

	// A client on this device is the node: it draws itself, so the node is
	// never sent to it. Earlier sessions may have, under the node's own id;
	// remove that from its map.
	if local {
		if del, err := cot.EntityDeleteCoT(&pb.Entity{Id: nodeID}); err == nil {
			_, _ = writer.Write(del)
			_ = writer.Flush()
		}
	}

	for {
		event, err := stream.Recv()
		if err != nil {
			logger.Error("Stream error", "clientID", clientID, "error", err)
			return
		}

		if event.Entity == nil {
			continue
		}

		// Anti-loop: don't reflect entities back to the connection that sent them
		if event.Entity.Controller != nil && event.Entity.Controller.Origin != nil && *event.Entity.Controller.Origin == trackerID {
			continue
		}

		if local && event.Entity.Id == nodeID {
			continue
		}

		// Don't replay old chat messages to newly connected clients
		if isOldChat(event.Entity, connectedAt) {
			continue
		}

		cotXML, cotErr := entityToCoTBytes(event)
		if cotErr != nil {
			logger.Error("Error converting entity", "clientID", clientID, "entityID", event.Entity.Id, "error", cotErr)
			continue
		}

		if cotXML == nil {
			continue
		}

		if verbose {
			logger.Debug("CoT XML", "clientID", clientID, "entityID", event.Entity.Id, "xml", string(cotXML))
		}

		if _, err := writer.Write(cotXML); err != nil {
			logger.Error("Write error", "clientID", clientID, "error", err)
			return
		}

		if err := writer.Flush(); err != nil {
			logger.Error("Flush error", "clientID", clientID, "error", err)
			return
		}

		sentCount++
		logger.Info("Sent entity", "clientID", clientID, "entityID", event.Entity.Id, "total", sentCount)
	}
}

func Run(ctx context.Context, logger *slog.Logger, _ string) error {
	controllerName := "tak"

	tcpServerSchema, _ := structpb.NewStruct(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"listen": map[string]any{
				"type":           "string",
				"title":          "Listen Address",
				"description":    "TCP address to accept incoming TAK connections",
				"default":        tcpServerDefaultListen,
				"ui:placeholder": "e.g. :8088 or 0.0.0.0:8088",
			},
			"self_position": map[string]any{
				"type":        "boolean",
				"title":       "Device Position from ATAK",
				"description": "Use the position ATAK on this device reports for itself as this device's position",
				"default":     false,
			},
		},
	})

	tcpClientSchema, _ := structpb.NewStruct(map[string]any{
		"type": "object",
		"ui:groups": []any{
			map[string]any{"key": "connection", "title": "Connection"},
			map[string]any{"key": "tls", "title": "TLS", "collapsed": true},
		},
		"properties": map[string]any{
			"address": map[string]any{
				"type":           "string",
				"title":          "Address",
				"description":    "Remote TAK server address",
				"ui:placeholder": "e.g. tak-server:8088",
				"ui:group":       "connection",
				"ui:order":       0,
			},
			"tls": map[string]any{
				"type":        "boolean",
				"title":       "Enable TLS",
				"description": "Connect using TLS encryption",
				"default":     false,
				"ui:group":    "tls",
				"ui:order":    0,
			},
			"tls_skip_verify": map[string]any{
				"type":        "boolean",
				"title":       "Skip Certificate Verification",
				"description": "Accept any server certificate (insecure)",
				"default":     false,
				"ui:group":    "tls",
				"ui:order":    1,
			},
			"tls_cert": map[string]any{
				"type":           "string",
				"title":          "Client Certificate",
				"description":    "Path to client certificate PEM file",
				"ui:placeholder": "e.g. ./certs/client.pem",
				"ui:group":       "tls",
				"ui:order":       2,
			},
			"tls_key": map[string]any{
				"type":           "string",
				"title":          "Client Key",
				"description":    "Path to client key PEM file",
				"ui:placeholder": "e.g. ./certs/client-key.pem",
				"ui:group":       "tls",
				"ui:order":       3,
			},
			"tls_ca": map[string]any{
				"type":           "string",
				"title":          "CA Certificate",
				"description":    "Path to CA certificate PEM file",
				"ui:placeholder": "e.g. ./certs/ca.pem",
				"ui:group":       "tls",
				"ui:order":       4,
			},
		},
		"required": []any{"address"},
	})

	udpSendSchema, _ := structpb.NewStruct(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"address": map[string]any{
				"type":           "string",
				"title":          "Destination Address",
				"description":    "UDP destination address",
				"ui:placeholder": "e.g. 192.168.1.100:4242",
				"ui:order":       0,
			},
			"max_rate_hz": map[string]any{
				"type":        "number",
				"title":       "Max Rate",
				"description": "Maximum entity broadcast rate (0 = unlimited)",
				"default":     0,
				"minimum":     0,
				"ui:unit":     "Hz",
				"ui:order":    1,
			},
		},
		"required": []any{"address"},
	})

	udpReceiveSchema, _ := structpb.NewStruct(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"listen": map[string]any{
				"type":           "string",
				"title":          "Listen Address",
				"description":    "UDP address to receive CoT data",
				"ui:placeholder": "e.g. :4242 or 0.0.0.0:4242",
			},
		},
		"required": []any{"listen"},
	})

	multicastSchema, _ := structpb.NewStruct(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"address": map[string]any{
				"type":           "string",
				"title":          "Multicast Address",
				"description":    "UDP multicast group address",
				"default":        "239.2.3.1:6969",
				"ui:placeholder": "e.g. 239.2.3.1:6969",
				"ui:order":       0,
			},
			"max_rate_hz": map[string]any{
				"type":        "number",
				"title":       "Max Rate",
				"description": "Maximum entity broadcast rate (0 = unlimited)",
				"default":     0,
				"minimum":     0,
				"ui:unit":     "Hz",
				"ui:order":    1,
			},
			"receive": map[string]any{
				"type":        "boolean",
				"title":       "Receive",
				"description": "Also take in CoT from the group, and ATAK's mesh chat from the chat group",
				"default":     true,
				"ui:order":    2,
			},
			"chat_address": map[string]any{
				"type":           "string",
				"title":          "Chat Group",
				"description":    "Multicast group ATAK sends All Chat Rooms to; empty to not receive mesh chat",
				"default":        meshChatGroup,
				"ui:placeholder": "e.g. " + meshChatGroup,
				"ui:order":       3,
			},
		},
	})

	serviceID := controllerName + ".service"

	if err := controller.Push(ctx, controllerName, &pb.Entity{
		Id:    serviceID,
		Label: proto.String("TAK"),
		Controller: &pb.Controller{
			Id: &controllerName,
		},
		Device: &pb.DeviceComponent{
			Category: proto.String("Network"),
		},
		Configurable: &pb.ConfigurableComponent{
			SupportedDeviceClasses: []*pb.DeviceClassOption{
				{
					Class:       "tcp_server",
					Label:       "TCP Server",
					Description: "Listen for TAK clients (e.g. ATAK/WinTAK) to connect over TCP. Each connected client receives CoT for the configured entities and can push CoT back.",
				},
				{
					Class:       "tcp_client",
					Label:       "TCP Client",
					Description: "Connect outbound to a TAK server (e.g. FreeTAKServer, TAKServer) over TCP. Use this to publish hydris's view into an existing TAK network.",
				},
				{
					Class:       "udp_send",
					Label:       "UDP Send",
					Description: "Send CoT as UDP unicast to a single address. Use this for simple one-way feeds to a fixed UDP listener.",
				},
				{
					Class:       "udp_receive",
					Label:       "UDP Receive",
					Description: "Listen for inbound CoT on a UDP port. Use this to ingest CoT from devices that send via UDP.",
				},
				{
					Class:       "multicast",
					Label:       "Multicast",
					Description: "Send and receive CoT on a UDP multicast group, as ATAK's mesh does: position reports on 239.2.3.1:6969, chat on 224.10.10.1:17012. Use this to join a local-network TAK mesh without a server.",
				},
			},
		},
		Interactivity: &pb.InteractivityComponent{
			Icon: proto.String("radio"),
		},
	}); err != nil {
		return fmt.Errorf("push service entity: %w", err)
	}

	classes := []controller.DeviceClass{
		{Class: "tcp_server", Label: "TCP Server", Schema: tcpServerSchema},
		{Class: "tcp_client", Label: "TCP Client", Schema: tcpClientSchema},
		{Class: "udp_send", Label: "UDP Send", Schema: udpSendSchema},
		{Class: "udp_receive", Label: "UDP Receive", Schema: udpReceiveSchema},
		{Class: "multicast", Label: "Multicast", Schema: multicastSchema},
	}

	go runATAK(ctx, logger, serviceID)

	return controller.WatchChildren(ctx, controllerName, serviceID, controllerName, classes, func(ctx context.Context, entityID string) error {
		return controller.Run(ctx, controllerName, entityID, func(ctx context.Context, entity *pb.Entity, ready func()) error {
			ready()
			switch entity.Device.GetClass() {
			case "tcp_server":
				return runTcpServer(ctx, logger, entity)
			case "tcp_client":
				return runTcpClient(ctx, logger, entity)
			case "udp_send":
				return runUdpSend(ctx, logger, entity)
			case "udp_receive":
				return runUdpReceive(ctx, logger, entity)
			case "multicast":
				return runMulticast(ctx, logger, entity)
			}
			return fmt.Errorf("unknown device class: %s", entity.Device.GetClass())
		})
	})
}

func configString(entity *pb.Entity, key, fallback string) string {
	if entity.Config != nil && entity.Config.Value != nil && entity.Config.Value.Fields != nil {
		if v, ok := entity.Config.Value.Fields[key]; ok && v.GetStringValue() != "" {
			return v.GetStringValue()
		}
	}
	return fallback
}

func configFloat32(entity *pb.Entity, key string, fallback float32) float32 {
	if entity.Config != nil && entity.Config.Value != nil && entity.Config.Value.Fields != nil {
		if v, ok := entity.Config.Value.Fields[key]; ok {
			return float32(v.GetNumberValue())
		}
	}
	return fallback
}

// configStringOr is configString, except that a value set to "" is kept:
// it lets a user turn off what the fallback would turn on.
func configStringOr(entity *pb.Entity, key, fallback string) string {
	if entity.Config != nil && entity.Config.Value != nil && entity.Config.Value.Fields != nil {
		if v, ok := entity.Config.Value.Fields[key]; ok {
			return v.GetStringValue()
		}
	}
	return fallback
}

func configBoolDefault(entity *pb.Entity, key string, fallback bool) bool {
	if entity.Config != nil && entity.Config.Value != nil && entity.Config.Value.Fields != nil {
		if v, ok := entity.Config.Value.Fields[key]; ok {
			return v.GetBoolValue()
		}
	}
	return fallback
}

func configBool(entity *pb.Entity, key string) bool {
	if entity.Config != nil && entity.Config.Value != nil && entity.Config.Value.Fields != nil {
		if v, ok := entity.Config.Value.Fields[key]; ok {
			return v.GetBoolValue()
		}
	}
	return false
}

// --- TCP Server ---

func runTcpServer(ctx context.Context, logger *slog.Logger, entity *pb.Entity) error {
	listenAddr := configString(entity, "listen", tcpServerDefaultListen)
	// on by default for the server added for ATAK, which predates the option
	selfPosition := configBoolDefault(entity, "self_position", entity.Id == atakServerID)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		logger.Info("Starting TAK TCP server", "entityID", entity.Id, "listenAddr", listenAddr)

		listener, err := net.Listen("tcp", listenAddr)
		if err != nil {
			logger.Error("Failed to start server, retrying in 5s", "entityID", entity.Id, "error", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
				continue
			}
		}

		logger.Info("TAK TCP server listening", "entityID", entity.Id, "listenAddr", listenAddr)

		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				_ = listener.Close()
			case <-done:
			}
		}()

		acceptErr := false
		for {
			conn, err := listener.Accept()
			if err != nil {
				if ctx.Err() != nil {
					close(done)
					_ = listener.Close()
					return ctx.Err()
				}
				logger.Error("Accept error, restarting in 5s", "entityID", entity.Id, "error", err)
				acceptErr = true
				break
			}
			go handleConn(ctx, conn, logger, entity.Id, isLocalTAKClient(entity.Id, conn.RemoteAddr()), selfPosition)
		}

		close(done)
		_ = listener.Close()

		if !acceptErr {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			continue
		}
	}
}

// --- TCP Client ---

func buildTLSConfig(entity *pb.Entity) (*tls.Config, error) {
	tlsConf := &tls.Config{}

	if configBool(entity, "tls_skip_verify") {
		tlsConf.InsecureSkipVerify = true
	}

	certPath := configString(entity, "tls_cert", "")
	keyPath := configString(entity, "tls_key", "")
	if certPath != "" && keyPath != "" {
		if err := builtin.ValidatePath(certPath); err != nil {
			return nil, fmt.Errorf("tls_cert: %w", err)
		}
		if err := builtin.ValidatePath(keyPath); err != nil {
			return nil, fmt.Errorf("tls_key: %w", err)
		}
		cert, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		tlsConf.Certificates = []tls.Certificate{cert}
	}

	caPath := configString(entity, "tls_ca", "")
	if caPath != "" {
		if err := builtin.ValidatePath(caPath); err != nil {
			return nil, fmt.Errorf("tls_ca: %w", err)
		}
		caCert, err := os.ReadFile(caPath)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caCert) {
			return nil, fmt.Errorf("failed to parse CA certificate from %s", caPath)
		}
		tlsConf.RootCAs = pool
	}

	return tlsConf, nil
}

func runTcpClient(ctx context.Context, logger *slog.Logger, entity *pb.Entity) error {
	address := configString(entity, "address", "")
	if address == "" {
		return fmt.Errorf("address is required")
	}
	useTLS := configBool(entity, "tls")

	var tlsConf *tls.Config
	if useTLS {
		var err error
		tlsConf, err = buildTLSConfig(entity)
		if err != nil {
			return err
		}
	}

	// Not pushed on exit: the entity may have just been expired, and a push
	// would resurrect it.
	var lastLink pb.LinkStatus
	pushLink := func(status pb.LinkStatus) {
		if status == lastLink || ctx.Err() != nil {
			return
		}
		lastLink = status
		_ = controller.Push(ctx, "tak", &pb.Entity{
			Id:   entity.Id,
			Link: &pb.LinkComponent{Status: status.Enum()},
		})
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		logger.Info("Connecting to TAK server", "entityID", entity.Id, "address", address, "tls", useTLS)

		var conn net.Conn
		var err error
		if useTLS {
			conn, err = tls.Dial("tcp", address, tlsConf)
		} else {
			conn, err = net.Dial("tcp", address)
		}
		if err != nil {
			logger.Error("Connection failed, retrying in 5s", "entityID", entity.Id, "error", err)
			pushLink(pb.LinkStatus_LinkStatusLost)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
				continue
			}
		}

		logger.Info("Connected to TAK server", "entityID", entity.Id, "address", address)
		pushLink(pb.LinkStatus_LinkStatusConnected)

		// handleConn blocks until the connection drops
		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				_ = conn.Close()
			case <-done:
			}
		}()

		handleConn(ctx, conn, logger, entity.Id, false, false)
		_ = conn.Close()
		close(done)

		if ctx.Err() != nil {
			return ctx.Err()
		}

		logger.Info("Disconnected, reconnecting in 5s", "entityID", entity.Id)
		pushLink(pb.LinkStatus_LinkStatusLost)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			continue
		}
	}
}

// --- UDP Send ---

func runUdpSend(ctx context.Context, logger *slog.Logger, entity *pb.Entity) error {
	address := configString(entity, "address", "")
	if address == "" {
		return fmt.Errorf("address is required")
	}
	maxRateHz := configFloat32(entity, "max_rate_hz", 0)

	destAddr, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		return fmt.Errorf("resolve address: %w", err)
	}

	udpConn, err := net.DialUDP("udp", nil, destAddr)
	if err != nil {
		return fmt.Errorf("dial UDP: %w", err)
	}
	defer func() { _ = udpConn.Close() }()

	logger.Info("UDP send started", "entityID", entity.Id, "destination", address)

	grpcConn, err := builtin.BuiltinClientConn("tak")
	if err != nil {
		return err
	}
	defer func() { _ = grpcConn.Close() }()

	client := pb.NewWorldServiceClient(grpcConn)

	req := &pb.ListEntitiesRequest{}
	if maxRateHz > 0 {
		req.Behaviour = &pb.WatchBehavior{MaxRateHz: &maxRateHz}
		logger.Info("Rate limiting enabled", "maxRateHz", maxRateHz)
	}

	stream, err := goclient.WatchEntitiesWithRetry(ctx, client, req)
	if err != nil {
		return err
	}

	var entitiesSent uint64
	startedAt := time.Now()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		event, err := stream.Recv()
		if err != nil {
			return err
		}

		if event.Entity == nil {
			continue
		}

		if isOldChat(event.Entity, startedAt) {
			continue
		}

		cotXML, cotErr := entityToCoTBytes(event)
		if cotErr != nil {
			logger.Error("Error converting entity", "entityID", event.Entity.Id, "error", cotErr)
			continue
		}
		if cotXML == nil {
			continue
		}

		if _, err := udpConn.Write(cotXML); err != nil {
			logger.Error("UDP write error", "error", err)
			continue
		}

		entitiesSent++
		_, _ = client.Push(ctx, &pb.EntityChangeRequest{
			Changes: []*pb.Entity{{
				Id: entity.Id,
				Metric: &pb.MetricComponent{Metrics: []*pb.Metric{
					{Kind: pb.MetricKind_MetricKindCount.Enum(), Unit: pb.MetricUnit_MetricUnitCount, Label: proto.String("entities sent"), Id: proto.Uint32(1), Val: &pb.Metric_Uint64{Uint64: entitiesSent}},
				}},
			}},
		})
	}
}

// --- UDP Receive ---

func runUdpReceive(ctx context.Context, logger *slog.Logger, entity *pb.Entity) error {
	listenAddr := configString(entity, "listen", "")
	if listenAddr == "" {
		return fmt.Errorf("listen address is required")
	}

	addr, err := net.ResolveUDPAddr("udp", listenAddr)
	if err != nil {
		return fmt.Errorf("resolve listen address: %w", err)
	}

	udpConn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return fmt.Errorf("listen UDP: %w", err)
	}
	defer func() { _ = udpConn.Close() }()

	go func() {
		<-ctx.Done()
		_ = udpConn.Close()
	}()

	logger.Info("UDP receive started", "entityID", entity.Id, "listenAddr", listenAddr)

	grpcConn, err := builtin.BuiltinClientConn("tak")
	if err != nil {
		return err
	}
	defer func() { _ = grpcConn.Close() }()

	client := pb.NewWorldServiceClient(grpcConn)

	buffer := make([]byte, 65535)
	var entitiesReceived uint64
	for {
		n, _, err := udpConn.ReadFromUDP(buffer)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			logger.Error("UDP read error", "error", err)
			continue
		}

		if n == 0 {
			continue
		}

		if verbose {
			logger.Debug("Received UDP datagram", "bytes", n, "data", string(buffer[:n]))
		}

		if ingestDatagram(ctx, logger, client, entity.Id, buffer[:n]) {
			entitiesReceived++
			pushReceivedMetric(ctx, client, entity.Id, entitiesReceived)
		}
	}
}

// tcpServerDefaultListen is where a tcp_server listens unless configured.
const tcpServerDefaultListen = ":8088"

// --- Multicast ---

func runMulticast(ctx context.Context, logger *slog.Logger, entity *pb.Entity) error {
	multicastAddr := configString(entity, "address", meshSAGroup)
	maxRateHz := configFloat32(entity, "max_rate_hz", 0)
	receive := configBoolDefault(entity, "receive", true)
	groups := []string{multicastAddr}
	if chat := configStringOr(entity, "chat_address", meshChatGroup); chat != "" && chat != multicastAddr {
		groups = append(groups, chat)
	}

	logger.Info("Starting UDP multicast", "entityID", entity.Id, "multicastAddr", multicastAddr, "maxRateHz", maxRateHz, "receive", receive)

	// Sending and receiving retry on their own: a receiver that cannot join
	// the group must not keep the broadcaster from sending.
	self := &multicastSelf{}
	jobs := map[string]func(context.Context) error{
		"send": func(ctx context.Context) error {
			return runMulticastBroadcaster(ctx, logger, entity.Id, multicastAddr, maxRateHz, self)
		},
	}
	if receive {
		jobs["receive"] = func(ctx context.Context) error {
			return runMulticastReceiver(ctx, logger, entity.Id, groups, self)
		}
	}
	retryEach(ctx, jobs, multicastRetryDelay, func(name string, err error) {
		logger.Error("Multicast error, retrying", "entityID", entity.Id, "side", name, "error", err, "in", multicastRetryDelay)
	})
	return ctx.Err()
}

const multicastRetryDelay = 5 * time.Second

// retryEach runs every job until ctx ends, each in its own goroutine. A job
// that returns before then is reported and run again after delay, without
// touching the others. It returns once all jobs have stopped.
func retryEach(ctx context.Context, jobs map[string]func(context.Context) error, delay time.Duration, failed func(name string, err error)) {
	var wg sync.WaitGroup
	for name, job := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				err := job(ctx)
				if ctx.Err() != nil {
					return
				}
				failed(name, err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
			}
		}()
	}
	wg.Wait()
}

func runMulticastBroadcaster(ctx context.Context, logger *slog.Logger, entityID string, multicastAddress string, maxRateHz float32, self *multicastSelf) error {
	mcastAddr, err := net.ResolveUDPAddr("udp", multicastAddress)
	if err != nil {
		return err
	}

	localAddr, err := net.ResolveUDPAddr("udp", "0.0.0.0:0")
	if err != nil {
		return err
	}

	udpConn, err := net.DialUDP("udp", localAddr, mcastAddr)
	if err != nil {
		return err
	}
	defer func() { _ = udpConn.Close() }()

	logger.Info("UDP multicast connection", "local", udpConn.LocalAddr(), "multicast", multicastAddress)

	// Loopback stays on, so TAK clients on this device hear the mesh from
	// us too; our own receiver drops what this socket sent.
	if a, ok := udpConn.LocalAddr().(*net.UDPAddr); ok {
		self.setPort(a.Port)
		defer self.setPort(0)
	}

	grpcConn, err := builtin.BuiltinClientConn("tak")
	if err != nil {
		return err
	}
	defer func() { _ = grpcConn.Close() }()

	client := pb.NewWorldServiceClient(grpcConn)

	req := &pb.ListEntitiesRequest{}
	if maxRateHz > 0 {
		req.Behaviour = &pb.WatchBehavior{MaxRateHz: &maxRateHz}
		logger.Info("Rate limiting enabled", "maxRateHz", maxRateHz)
	}

	stream, err := goclient.WatchEntitiesWithRetry(ctx, client, req)
	if err != nil {
		return err
	}

	var entitiesSent uint64
	startedAt := time.Now()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		event, err := stream.Recv()
		if err != nil {
			return err
		}

		if event.Entity == nil {
			continue
		}

		// what this link took in from the mesh goes not back out to it
		if event.Entity.Controller.GetOrigin() == entityID {
			continue
		}

		if isOldChat(event.Entity, startedAt) {
			continue
		}

		cotXML, cotErr := entityToCoTBytes(event)
		if cotErr != nil {
			logger.Error("Error converting entity", "entityID", event.Entity.Id, "error", cotErr)
			continue
		}
		if cotXML == nil {
			continue
		}

		if verbose {
			logger.Debug("CoT XML", "entityID", event.Entity.Id, "xml", string(cotXML))
		}

		if _, err := udpConn.Write(cotXML); err != nil {
			logger.Error("UDP write error", "error", err)
			continue
		}

		entitiesSent++
		_, _ = client.Push(ctx, &pb.EntityChangeRequest{
			Changes: []*pb.Entity{{
				Id: entityID,
				Metric: &pb.MetricComponent{Metrics: []*pb.Metric{
					{Kind: pb.MetricKind_MetricKindCount.Enum(), Unit: pb.MetricUnit_MetricUnitCount, Label: proto.String("entities sent"), Id: proto.Uint32(1), Val: &pb.Metric_Uint64{Uint64: entitiesSent}},
				}},
			}},
		})
	}
}

// --- Helpers ---

func entityToCoTBytes(event *pb.EntityChangeEvent) ([]byte, error) {
	event = &pb.EntityChangeEvent{T: event.T, Entity: localTAK.outbound(event.Entity)}
	if event.T == pb.EntityChange_EntityChangeExpired {
		del, err := cot.EntityDeleteCoT(event.Entity)
		if err != nil {
			return nil, err
		}
		shapeDel, err := cot.EntityShapeDeleteCoT(event.Entity)
		if err != nil {
			return nil, err
		}
		return append(del, shapeDel...), nil
	}
	if event.Entity.Chat != nil {
		return cot.EntityToChatCoT(event.Entity)
	}

	// Marker and shape are separate CoT events; an entity can have both.
	marker, err := cot.EntityToCoT(event.Entity)
	if err != nil {
		return nil, err
	}
	shape, err := cot.EntityToShapeCoT(event.Entity)
	if err != nil {
		return nil, err
	}
	if marker == nil && shape == nil {
		return nil, nil
	}
	return append(marker, shape...), nil
}

// isOldChat returns true if the entity is a chat message created before the
// given cutoff time. Used to avoid replaying stale chat on new connections.
func isOldChat(entity *pb.Entity, cutoff time.Time) bool {
	if entity.Chat == nil {
		return false
	}
	if entity.Lifetime != nil && entity.Lifetime.From != nil {
		return entity.Lifetime.From.AsTime().Before(cutoff)
	}
	return false
}

func init() {
	builtin.Register("tak", Run)
}
