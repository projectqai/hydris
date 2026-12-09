package engine

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"

	"connectrpc.com/connect"
	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/projectqai/hydris/engine/history"
	"github.com/projectqai/hydris/pkg/tracing"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	otelcodes "go.opentelemetry.io/otel/codes"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type policyVerdict int

const (
	verdictNone policyVerdict = iota
	verdictAllow
	verdictDeny
)

type compiledRule struct {
	action  pb.PolicyAction
	program cel.Program // nil = unconditional match
	celExpr string
}

type PolicyEvaluator struct {
	mu         sync.RWMutex
	rules      []compiledRule // global authorization chain (authz.policy)
	authnRules []compiledRule // connection-identity chain (authn.policy)
	anchors    *anchorSet     // trust anchors configured under authn.service
	env        *cel.Env
	world      *WorldServer
}

// failClosedPolicy is the minimal safety net used only when no policy entity is
// present (e.g. defaults disabled or the entity was wiped). It allows local and
// builtin callers so the node can still administer itself and an operator can
// restore a policy, and denies everything else. The real default policy ships in
// builtin/defaults.yaml.
func failClosedPolicy() *pb.PolicyComponent {
	return &pb.PolicyComponent{Rules: []*pb.PolicyRule{
		{Action: pb.PolicyAction_PolicyActionAllow, Cel: celStr(`is.local || is.builtin`), Label: celStr("local or builtin")},
		{Action: pb.PolicyAction_PolicyActionDeny, Label: celStr("fail closed")},
	}}
}

func celStr(s string) *string { return &s }

func NewPolicyEvaluator(world *WorldServer) *PolicyEvaluator {
	env, err := newCELEnv(world)
	if err != nil {
		slog.Error("failed to create CEL environment", "error", err)
		return &PolicyEvaluator{world: world}
	}
	return &PolicyEvaluator{env: env, world: world}
}

func newCELEnv(world *WorldServer) (*cel.Env, error) {
	var adapter types.Adapter
	env, err := cel.NewEnv(
		cel.Types(&pb.Entity{}),
		cel.Variable("source", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("actor", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("is", cel.MapType(cel.StringType, cel.BoolType)),
		cel.Variable("method", cel.StringType),
		cel.Variable("path", cel.StringType),
		// the component of a stream a request is about (its field name, e.g.
		// "video_frame"), "" otherwise
		cel.Variable("component", cel.StringType),
		cel.Variable("change", cel.ObjectType("world.Entity")),
		cel.Function("head",
			cel.Overload("head_string",
				[]*cel.Type{cel.StringType},
				cel.ObjectType("world.Entity"),
				cel.UnaryBinding(func(id ref.Val) ref.Val {
					entityID, ok := id.Value().(string)
					if !ok || entityID == "" {
						return adapter.NativeToValue(&pb.Entity{})
					}
					world.l.RLock()
					es, ok := world.head[entityID]
					world.l.RUnlock()
					if !ok {
						return adapter.NativeToValue(&pb.Entity{})
					}
					return adapter.NativeToValue(es.entity)
				}),
			),
		),
		// components(entity) lists the populated fields of an entity by proto
		// field name, so a policy can allow-list what a change may carry:
		//   components(change).all(c, c in ["geo", "label"])
		cel.Function("components",
			cel.Overload("components_entity",
				[]*cel.Type{cel.ObjectType("world.Entity")},
				cel.ListType(cel.StringType),
				cel.UnaryBinding(func(v ref.Val) ref.Val {
					names := []string{}
					if e, ok := v.Value().(*pb.Entity); ok && e != nil {
						e.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
							if fd.Name() != "id" {
								names = append(names, string(fd.Name()))
							}
							return true
						})
					}
					return adapter.NativeToValue(names)
				}),
			),
		),
		cel.Function("inCIDR",
			cel.MemberOverload("string_inCIDR_string",
				[]*cel.Type{cel.StringType, cel.StringType},
				cel.BoolType,
				cel.BinaryBinding(celInCIDR),
			),
		),
	)
	if err != nil {
		return nil, err
	}
	adapter = env.CELTypeAdapter()
	return env, nil
}

func celInCIDR(lhs, rhs ref.Val) ref.Val {
	ip, ok1 := lhs.Value().(string)
	cidr, ok2 := rhs.Value().(string)
	if !ok1 || !ok2 {
		return types.Bool(false)
	}
	_, network, err := net.ParseCIDR(cidr)
	if err != nil {
		return types.Bool(false)
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return types.Bool(false)
	}
	return types.Bool(network.Contains(parsed))
}

// Rebuild recompiles the authorization chain (authz.policy) and the
// connection-identity chain (authn.policy) from their singleton entities
// (shipped in defaults.yaml, editable at runtime). If authz.policy carries no
// PolicyComponent — e.g. defaults were disabled — it falls back to a fail-closed
// chain so a node is never left wide open. Caller must NOT hold world.l.
func (pe *PolicyEvaluator) Rebuild() {
	if pe == nil || pe.env == nil {
		return
	}

	pe.world.l.RLock()
	var pc, ac *pb.PolicyComponent
	if es, ok := pe.world.head[authzPolicyEntity]; ok {
		pc = es.entity.GetPolicy()
	}
	if es, ok := pe.world.head[authnPolicyEntity]; ok {
		ac = es.entity.GetPolicy()
	}
	anchors := pe.world.buildAnchorSetLocked()
	pe.world.l.RUnlock()
	if pc == nil {
		pc = failClosedPolicy()
	}

	rules := pe.compileChain(pc)
	authnRules := pe.compileChain(ac) // nil ac → nil rules → built-in authn fallback

	pe.mu.Lock()
	pe.rules = rules
	pe.authnRules = authnRules
	pe.anchors = anchors
	pe.mu.Unlock()

	pe.world.recheckStreams()

	if len(rules) > 0 {
		slog.Info("policy rebuilt", "rules", len(rules), "authn", len(authnRules), "anchors", len(anchors.ids))
	}
}

func (pe *PolicyEvaluator) anchorSet() *anchorSet {
	pe.mu.RLock()
	defer pe.mu.RUnlock()
	return pe.anchors
}

func (pe *PolicyEvaluator) compileChain(pc *pb.PolicyComponent) []compiledRule {
	if pc == nil {
		return nil
	}
	var rules []compiledRule
	for _, r := range pc.Rules {
		cr := compiledRule{action: r.Action}
		if r.Cel != nil && *r.Cel != "" {
			cr.celExpr = *r.Cel
			ast, issues := pe.env.Compile(*r.Cel)
			if issues != nil && issues.Err() != nil {
				slog.Error("policy CEL compile error", "cel", *r.Cel, "error", issues.Err())
				continue
			}
			prg, err := pe.env.Program(ast)
			if err != nil {
				slog.Error("policy CEL program error", "cel", *r.Cel, "error", err)
				continue
			}
			cr.program = prg
		}
		rules = append(rules, cr)
	}
	return rules
}

// Interceptor returns the policy interceptor. It implements connect.Interceptor
// (not just the unary func) so that client-streaming handlers — notably
// ArtifactService.UploadArtifact — are also authenticated and authorized;
// a unary-only interceptor would leave streaming uploads completely open.
func (pe *PolicyEvaluator) Interceptor() connect.Interceptor {
	return &policyInterceptor{pe: pe}
}

type policyInterceptor struct{ pe *PolicyEvaluator }

// authContext records the builtin name / federation node for in-process callers,
// resolves the connection's actor identity via authn.policy (once per
// connection), and attaches it to the context.
func (i *policyInterceptor) authContext(ctx context.Context, header http.Header, peerAddr string) (context.Context, error) {
	isBufconn, _ := ctx.Value(builtinConnKey).(bool)
	if isBufconn {
		// Builtins are in-process and trusted: they declare the role they relay
		// for (name, federation node) and, optionally, the identity they act as.
		// These headers are gated on the bufconn — a remote peer reaches a
		// different listener and can never set them.
		if name := header.Get("X-Builtin-Name"); name != "" {
			ctx = context.WithValue(ctx, builtinNameKey, name)
		}
		if node := header.Get("X-Federation-Node"); node != "" {
			ctx = context.WithValue(ctx, federationNodeKey, node)
		}
		// One value per identity, never split: an id that is not a valid entity
		// id names no identity and is dropped.
		var claimed []string
		for _, id := range header.Values("X-Builtin-Claimed-Actor") {
			if isURLSafeID(id) {
				claimed = append(claimed, id)
			}
		}
		if len(claimed) > 0 {
			ctx = context.WithValue(ctx, claimedActorsKey, claimed)
		}
		// A declared actor (e.g. federation's link entity) is honored verbatim;
		// only authn.policy resolution is skipped, not authorization.
		if actor := header.Get("X-Builtin-Actor"); actor != "" {
			return context.WithValue(ctx, actorKey, actor), nil
		}
	}

	pc, _ := ctx.Value(peerEntityKey).(*peerConn)
	actor, err := i.pe.resolveActor(pc, parsePeer(peerAddr), isBufconn)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, actorKey, actor), nil
}

// resolveActor resolves who a connection is via authn.policy, exactly once per
// connection (cached on the peerConn). An empty result denies the connection.
// Connections with no peerConn (in-process bufconn, loopback) are resolved per
// call — cheap, and they have no cert to cache anyway.
func (pe *PolicyEvaluator) resolveActor(pc *peerConn, peer peerContext, isBufconn bool) (string, error) {
	// resolve validates any presented mTLS chain (denying if it fails) and then
	// runs authn.policy. Returns "" to deny.
	resolve := func() string {
		var certs []*x509.Certificate
		if pc != nil {
			certs = connPeerCerts(pc)
		}
		verified, err := pe.world.verifyMTLS(certs, pe.anchorSet())
		if err != nil {
			// A certificate was presented but did not validate against our CA.
			slog.Warn("authn rejected unverifiable mTLS certificate", "source", peer.address, "error", err)
			return ""
		}
		return pe.evalAuthn(peer, isBufconn, verified)
	}

	var actor string
	if pc != nil {
		pc.idOnce.Do(func() { pc.actor = resolve() })
		actor = pc.actor
	} else {
		actor = resolve()
	}
	if actor == "" {
		slog.Warn("authn denied connection", "source", peer.address)
		return "", connect.NewError(connect.CodePermissionDenied, fmt.Errorf("connection identity denied"))
	}
	return actor, nil
}

// connPeerCerts returns the mTLS peer certificates a connection presented (leaf
// first), or nil when there is no client certificate. The accepted connection is
// wrapped (trackedConn → peekedConn → *tls.Conn after the mux terminates TLS), so
// it walks the Unwrap chain until it reaches the *tls.Conn.
func connPeerCerts(pc *peerConn) []*x509.Certificate {
	if pc == nil {
		return nil
	}
	c := pc.conn
	for c != nil {
		if tlsConn, ok := c.(*tls.Conn); ok {
			return tlsConn.ConnectionState().PeerCertificates
		}
		u, ok := c.(interface{ Unwrap() net.Conn })
		if !ok {
			return nil
		}
		c = u.Unwrap()
	}
	return nil
}

// evalAuthn runs the authn.policy chain to resolve a connection's actor identity.
// Each rule's CEL returns a string; the first non-empty result wins ("" = deny).
// When authn.policy is absent it falls back to: trusted → trusted.actor, else
// anonymous, so a node is never left unreachable.
func (pe *PolicyEvaluator) evalAuthn(peer peerContext, isBufconn bool, verified *verifiedCert) string {
	pe.mu.RLock()
	rules := pe.authnRules
	pe.mu.RUnlock()

	// source.mtls.verified carries only cryptographically validated identity (the
	// connection is denied before we get here if a presented cert failed to
	// validate); fields are empty when no client certificate was presented.
	//
	// anchor is the trust statement — the entity id of the anchor that rooted the
	// chain, "" for this node's own CA. serial is the leaf subject serialNumber; a
	// certificate says whatever its issuer put in it, so a rule must gate on anchor
	// before it believes a serial.
	mtls := map[string]any{"cn": "", "fingerprint": "", "ca": "", "self": false, "anchor": "", "serial": ""}
	if verified != nil {
		mtls["cn"] = verified.cn
		mtls["fingerprint"] = verified.fingerprint
		mtls["ca"] = verified.ca
		mtls["self"] = verified.self
		mtls["anchor"] = verified.anchor
		mtls["serial"] = verified.serial
	}

	flags := newIsFlags()
	flags["local"] = peer.local
	flags["builtin"] = isBufconn
	act := map[string]any{
		"is": flags,
		"source": map[string]any{
			"address": peer.address,
			"port":    peer.port,
			"mtls":    map[string]any{"verified": mtls},
		},
		// Keep the shared CEL env satisfied; unused by authn rules.
		"actor":  map[string]any{"id": ""},
		"method": "",
		"path":   "",
		"change": &pb.Entity{},
	}

	if len(rules) == 0 {
		// Mirror the shipped authn.policy default so the node stays governable even
		// with no policy entity loaded: loopback/in-process and a peer presenting
		// this node's own cert are admin; everyone else is anonymous.
		if peer.local || isBufconn || (verified != nil && verified.self) {
			return adminActorEntity
		}
		return anonymousEntity
	}
	for _, r := range rules {
		if r.program == nil {
			continue
		}
		out, _, err := r.program.Eval(act)
		if err != nil {
			slog.Warn("authn CEL eval error", "cel", r.celExpr, "error", err)
			continue
		}
		if s, ok := out.Value().(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func (i *policyInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	if i.pe == nil {
		return next
	}
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		ctx, err := i.checkUnary(ctx, req)
		if err != nil {
			return nil, err
		}
		return next(ctx, req)
	}
}

// checkUnary authenticates and authorizes req inside a "policy.check" span
// that only times the check, and returns the ctx carrying the resolved actor.
func (i *policyInterceptor) checkUnary(ctx context.Context, req connect.AnyRequest) (context.Context, error) {
	_, span := tracing.Tracer().Start(ctx, "policy.check")
	defer span.End()
	ctx, err := i.authContext(ctx, req.Header(), req.Peer().Addr)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, "authn denied")
		return nil, err
	}
	if actor := actorFromContext(ctx); actor != "" {
		span.SetAttributes(tracing.AttrActor.String(actor))
	}
	if err := i.pe.check(ctx, req); err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, "authz denied")
		return nil, err
	}
	return ctx, nil
}

// WrapStreamingClient is a no-op: this interceptor only guards the server side.
func (i *policyInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

// WrapStreamingHandler authenticates the stream and authorizes it on the first
// received message: uploads and downloads by their target entity (before any
// blob is stored), everything else as check does a unary request.
func (i *policyInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	if i.pe == nil {
		return next
	}
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		ctx, err := i.authContext(ctx, conn.RequestHeader(), conn.Peer().Addr)
		if err != nil {
			return err
		}
		return next(ctx, &policyStreamConn{StreamingHandlerConn: conn, pe: i.pe, ctx: ctx})
	}
}

// policyStreamConn wraps a streaming handler connection to run a policy check on
// the first message of an upload, keyed by the target entity ID.
type policyStreamConn struct {
	connect.StreamingHandlerConn
	pe      *PolicyEvaluator
	ctx     context.Context
	checked bool
}

func (c *policyStreamConn) Receive(m any) error {
	if err := c.StreamingHandlerConn.Receive(m); err != nil {
		return err
	}
	if c.checked {
		return nil
	}
	c.checked = true
	switch req := m.(type) {
	case *pb.UploadArtifactRequest:
		entityID, _, _ := strings.Cut(req.GetId(), "/")
		return c.pe.checkArtifactStream(c.ctx, c.Spec().Procedure, c.Peer().Addr, entityID, true)
	case *pb.DownloadArtifactRequest:
		if idRef := req.GetId(); idRef != "" {
			entityID, _, _ := strings.Cut(idRef, "/")
			return c.pe.checkArtifactStream(c.ctx, c.Spec().Procedure, c.Peer().Addr, entityID, false)
		}
		return nil
	}
	// every other stream is authorized on its first message as a unary
	// call of it would be: WatchEntities and the like
	return c.pe.checkMsg(c.ctx, c.Spec().Procedure, c.Peer().Addr, m)
}

// checkArtifactStream authorizes a streaming artifact transfer for entityID
// before any bytes are read or written. write distinguishes upload from
// download so the credential/identity gates (which differ for read vs write)
// apply correctly.
func (pe *PolicyEvaluator) checkArtifactStream(ctx context.Context, proc, peerAddr, entityID string, write bool) error {
	pe.mu.RLock()
	rules := pe.rules
	pe.mu.RUnlock()
	if len(rules) == 0 {
		return nil
	}
	isBuiltin, _ := ctx.Value(builtinConnKey).(bool)
	builtinName, _ := ctx.Value(builtinNameKey).(string)
	federationNode, _ := ctx.Value(federationNodeKey).(string)
	peer := parsePeer(peerAddr)
	ec := pe.evalCtxFor(peer, peer.local, isBuiltin, builtinName, federationNode, actorFromContext(ctx))
	ec.claimedActors, _ = ctx.Value(claimedActorsKey).([]string)
	f := newIsFlags()
	f["grpc"] = true
	if write {
		f["write"] = true
		f["upload"] = true
	} else {
		f["read"] = true
	}
	activation := buildGRPCActivation(ec, f, &pb.Entity{Id: entityID})
	v := pe.evalChain(rules, activation, 0)
	return verdictToError(v, proc, ec.peer)
}

// streamCtx is who calls a stream RPC, for checkStreamAs.
func (pe *PolicyEvaluator) streamCtx(ctx context.Context, peerAddr string) evalCtx {
	isBuiltin, _ := ctx.Value(builtinConnKey).(bool)
	builtinName, _ := ctx.Value(builtinNameKey).(string)
	federationNode, _ := ctx.Value(federationNodeKey).(string)
	peer := parsePeer(peerAddr)
	ec := pe.evalCtxFor(peer, peer.local, isBuiltin, builtinName, federationNode, actorFromContext(ctx))
	ec.claimedActors, _ = ctx.Value(claimedActorsKey).([]string)
	return ec
}

// scopeChange is what a rule sees as change for a stream scope: the
// entity's id and the component, set but empty, so that a rule testing
// has(change.<component>) applies to streams of it as to pushes.
func scopeChange(entityID, component string) *pb.Entity {
	change := &pb.Entity{Id: entityID}
	m := change.ProtoReflect()
	if fd := m.Descriptor().Fields().ByName(protoreflect.Name(component)); fd != nil &&
		fd.Message() != nil && !fd.IsList() && !fd.IsMap() {
		m.Mutable(fd)
	}
	return change
}

// checkStreamAs authorizes reading or writing one component of an entity
// through a stream, as ec. The rules see is.stream with is.read or
// is.write, the entity with that component (scopeChange) as change, and
// the component's field name as component.
func (pe *PolicyEvaluator) checkStreamAs(ec evalCtx, proc, entityID, component string, write bool) error {
	pe.mu.RLock()
	rules := pe.rules
	pe.mu.RUnlock()
	if len(rules) == 0 {
		return nil
	}
	f := newIsFlags()
	f["grpc"] = true
	f["stream"] = true
	if write {
		f["write"] = true
	} else {
		f["read"] = true
	}
	activation := buildGRPCActivation(ec, f, scopeChange(entityID, component))
	activation["component"] = component
	if pe.evalChain(rules, activation, 0) == verdictDeny {
		slog.Warn("policy denied", "source", ec.peer.address, "actor", ec.actor, "procedure", proc, "entity", entityID, "component", component)
		return connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("policy denied %s on entity %s component %s", proc, entityID, component))
	}
	return nil
}

// CheckStreamRead applies the stream read rule (checkStreamAs) to the
// caller of a Connect handler: ctx and peerAddr are its request's. For
// services that read streams on a caller's behalf, like the media
// service's GrabFrame and the history's ReadStream.
func (pe *PolicyEvaluator) CheckStreamRead(ctx context.Context, proc, peerAddr, entityID string, component pb.EntityComponent) error {
	if pe == nil {
		return nil
	}
	return pe.checkStreamAs(pe.streamCtx(ctx, peerAddr), proc, entityID, history.ComponentName(int32(component)), false)
}

// StreamReadAuthorizer resolves who opened a media session and returns what
// checks each of its subscriptions: the same stream read rule
// (checkStreamAs), as that identity.
func (pe *PolicyEvaluator) StreamReadAuthorizer(r *http.Request) (func(ctx context.Context, entityID string, component pb.EntityComponent) error, error) {
	if pe == nil {
		return nil, nil
	}
	peer := parsePeer(r.RemoteAddr)
	pc, _ := r.Context().Value(peerEntityKey).(*peerConn)
	actor, err := pe.resolveActor(pc, peer, false)
	if err != nil {
		return nil, err
	}
	return func(_ context.Context, entityID string, component pb.EntityComponent) error {
		ec := pe.evalCtxFor(peer, peer.local, false, "", "", actor)
		return pe.checkStreamAs(ec, "media session", entityID, history.ComponentName(int32(component)), false)
	}, nil
}

// AllowMedia reports whether a media client from remoteAddr may access camera
// streams. Media is gated by the ordinary read entitlement: it evaluates the
// global policy as an anonymous read of a /media/ path (RTSP carries no
// per-request credentials, so the caller is anonymous). Localhost remains
// allowed via is.local.
func (pe *PolicyEvaluator) AllowMedia(remoteAddr string) bool {
	if pe == nil {
		return true
	}
	pe.mu.RLock()
	rules := pe.rules
	pe.mu.RUnlock()
	if len(rules) == 0 {
		return true
	}
	peer := parsePeer(remoteAddr)
	ec := pe.evalCtxFor(peer, peer.local, false, "", "", "")
	activation := buildHTTPActivation(ec, "GET", "/media/rtsp")
	return pe.evalChain(rules, activation, 0) != verdictDeny
}

// Middleware wraps an http.Handler with policy evaluation for non-Connect
// HTTP endpoints (media, artifacts, plugins, etc.). Connect RPC paths are
// skipped here because the Connect interceptor handles them with richer
// request context.
func (pe *PolicyEvaluator) Middleware(next http.Handler) http.Handler {
	if pe == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pe.mu.RLock()
		rules := pe.rules
		pe.mu.RUnlock()

		if len(rules) == 0 {
			next.ServeHTTP(w, r)
			return
		}

		// Skip Connect/gRPC service paths — handled by the Connect interceptor.
		if strings.Contains(r.URL.Path, ".") && strings.HasPrefix(r.URL.Path, "/") {
			parts := strings.SplitN(r.URL.Path[1:], "/", 2)
			if len(parts) == 2 && strings.Contains(parts[0], ".") {
				next.ServeHTTP(w, r)
				return
			}
		}

		peer := parsePeer(r.RemoteAddr)
		pc, _ := r.Context().Value(peerEntityKey).(*peerConn)
		actor, err := pe.resolveActor(pc, peer, false)
		if err != nil {
			slog.Warn("authn denied", "source", peer.address, "path", r.URL.Path)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		ec := pe.evalCtxFor(peer, peer.local, false, "", "", actor)
		activation := buildHTTPActivation(ec, r.Method, r.URL.Path)
		// A media session negotiates over POST but only consumes streams, so
		// gate it on the read entitlement rather than cop_write; each
		// subscription is checked on its own (StreamReadAuthorizer).
		if r.URL.Path == "/media/session" {
			if f, ok := activation["is"].(map[string]bool); ok {
				f["read"] = true
				f["write"] = false
			}
		}
		// Bind the target entity for artifact routes so entity-scoped gates
		// (e.g. credential/identity protection on auth:* and secrets:*) and
		// Defer can evaluate against the real target rather than an empty one.
		entityID := artifactEntityFromPath(r.URL.Path)
		if entityID != "" {
			if ch, ok := activation["change"].(*pb.Entity); ok {
				ch.Id = entityID
			}
			if f, ok := activation["is"].(map[string]bool); ok && f["write"] {
				f["upload"] = true
			}
		}
		v := pe.evalChain(rules, activation, 0)
		if v == verdictDeny {
			slog.Warn("policy denied", "source", ec.peer.address, "actor", ec.actor, "path", r.URL.Path, "method", r.Method)
			http.Error(w, "policy denied", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// artifactEntityFromPath returns the entity ID addressed by an /artifacts/{id}
// or /artifacts/{id}/{key} request path, or "" for other paths. Entity IDs
// never contain '/', so the first path segment after the prefix is the id.
func artifactEntityFromPath(path string) string {
	const prefix = "/artifacts/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	rest := path[len(prefix):]
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[:i]
	}
	return rest
}

// evalCtx bundles the per-request authorization inputs shared by every
// activation: the network peer, whether it is a loopback peer (local) and/or an
// in-process builtin caller (builtin), the originating builtin name (if any),
// the authenticated actor identity, and the identities the builtin declared
// that actor claims (a plugin's hydris.actors).
type evalCtx struct {
	peer           peerContext
	local          bool
	builtin        bool
	federation     bool
	builtinName    string
	federationNode string
	actor          string
	claimedActors  []string
}

// evalCtxFor resolves the actor (defaulting to anonymous) and derives the scope
// flags. Identity now comes from authn.policy, so the scope flags simply report
// the connection's nature: is.local for loopback, is.builtin for in-process
// callers, and is.federation when the federation builtin relays a remote node.
func (pe *PolicyEvaluator) evalCtxFor(peer peerContext, local, builtin bool, builtinName, federationNode, actor string) evalCtx {
	if actor == "" {
		actor = anonymousEntity
	}
	federation := builtin && builtinName == "federation"
	if !federation {
		federationNode = ""
	}
	return evalCtx{peer: peer, local: local, builtin: builtin, federation: federation, builtinName: builtinName, federationNode: federationNode, actor: actor}
}

func (pe *PolicyEvaluator) check(ctx context.Context, req connect.AnyRequest) error {
	return pe.checkMsg(ctx, req.Spec().Procedure, req.Peer().Addr, req.Any())
}

// checkMsg authorizes one request message of proc, unary or the first of a
// stream.
func (pe *PolicyEvaluator) checkMsg(ctx context.Context, proc, peerAddr string, msg any) error {
	pe.mu.RLock()
	rules := pe.rules
	pe.mu.RUnlock()

	if len(rules) == 0 {
		return nil
	}

	peerInfo := parsePeer(peerAddr)
	isBuiltin, _ := ctx.Value(builtinConnKey).(bool)
	builtinName, _ := ctx.Value(builtinNameKey).(string)
	federationNode, _ := ctx.Value(federationNodeKey).(string)
	ec := pe.evalCtxFor(peerInfo, peerInfo.local, isBuiltin, builtinName, federationNode, actorFromContext(ctx))
	ec.claimedActors, _ = ctx.Value(claimedActorsKey).([]string)

	switch m := msg.(type) {
	case *pb.EntityChangeRequest:
		return pe.checkEntityChange(ec, proc, rules, m)

	case *pb.ExpireEntityRequest:
		if m.Filter == nil {
			return pe.checkSingleEntity(ec, proc, rules, m.Id, isFlags("expire"))
		}
		// every entity the filter selects must be expirable by the caller,
		// otherwise the whole request is denied, as with a multi-entity Push
		pe.world.l.RLock()
		matched := pe.world.expireMatchesLocked(m.Filter)
		ids := make([]string, len(matched))
		for i, es := range matched {
			ids[i] = es.entity.Id
		}
		pe.world.l.RUnlock()
		for _, id := range ids {
			if err := pe.checkSingleEntity(ec, proc, rules, id, isFlags("expire")); err != nil {
				return err
			}
		}
		return nil

	case *pb.RunTaskRequest:
		return pe.checkSingleEntity(ec, proc, rules, m.EntityId, isFlags("task"))

	case *pb.CancelTaskRequest:
		return pe.checkSingleEntity(ec, proc, rules, m.ExecutionId, isFlags("task"))

	case *pb.StreamWriteRequest, *pb.StreamRequest, *pb.OpenStream:
		// authorized by the stream handlers, per entity and component
		// (checkStreamAs): one request can name several of them
		return nil

	case *pb.HistoryReadStreamRequest:
		// authorized by the history service as a read of the component
		// (CheckStreamRead)
		return nil

	case *pb.GrabFrameRequest:
		// authorized by the media service as a read of the component
		// (CheckStreamRead)
		return nil

	default:
		flags := isReadFlags(proc)
		activation := buildGRPCActivation(ec, flags, &pb.Entity{})
		v := pe.evalChain(rules, activation, 0)
		return verdictToError(v, proc, ec.peer)
	}
}

func (pe *PolicyEvaluator) checkEntityChange(ec evalCtx, proc string, rules []compiledRule, m *pb.EntityChangeRequest) error {
	return pe.checkChanges(ec, proc, rules, m.Changes, m.Replacements, false)
}

// checkStreamValues authorizes the values written through a stream (Write
// or a session) that carry components which are reconciled into head: each
// as a push of that entity, so that a stream write can do nothing a push of
// it could not. The rules see is.push and is.stream, and the whole value as
// change. Values of only sampled components are authorized by their scopes
// (checkStreamAs).
func (pe *PolicyEvaluator) checkStreamValues(ec evalCtx, proc string, values []*pb.Entity) error {
	if pe == nil {
		return nil
	}
	pe.mu.RLock()
	rules := pe.rules
	pe.mu.RUnlock()
	if len(rules) == 0 {
		return nil
	}
	var reconciled []*pb.Entity
	for _, e := range values {
		if len(reconciledFields(e)) > 0 {
			reconciled = append(reconciled, e)
		}
	}
	if len(reconciled) == 0 {
		return nil
	}
	return pe.checkChanges(ec, proc, rules, reconciled, nil, true)
}

// checkChanges authorizes changes and replacements as a push; stream says
// they were written through a stream.
func (pe *PolicyEvaluator) checkChanges(ec evalCtx, proc string, rules []compiledRule, changes, replacements []*pb.Entity, stream bool) error {
	type evalItem struct {
		flags    map[string]bool
		entityID string
		change   *pb.Entity
	}
	var items []evalItem

	pe.world.l.RLock()
	for _, e := range changes {
		f := newIsFlags()
		f["grpc"] = true
		f["write"] = true
		f["push"] = true
		f["stream"] = stream
		if _, ok := pe.world.head[e.Id]; ok {
			f["update"] = true
		} else {
			f["create"] = true
		}
		items = append(items, evalItem{flags: f, entityID: e.Id, change: e})
	}
	for _, e := range replacements {
		f := newIsFlags()
		f["grpc"] = true
		f["write"] = true
		f["push"] = true
		f["stream"] = stream
		f["replace"] = true
		items = append(items, evalItem{flags: f, entityID: e.Id, change: e})
	}
	pe.world.l.RUnlock()

	for _, item := range items {
		activation := buildGRPCActivation(ec, item.flags, item.change)
		v := pe.evalChain(rules, activation, 0)
		if v == verdictDeny {
			slog.Warn("policy denied", "source", ec.peer.address, "actor", ec.actor, "procedure", proc, "entity", item.entityID)
			return connect.NewError(connect.CodePermissionDenied,
				fmt.Errorf("policy denied %s on entity %s", proc, item.entityID))
		}
	}
	return nil
}

func (pe *PolicyEvaluator) checkSingleEntity(ec evalCtx, proc string, rules []compiledRule, entityID string, flags map[string]bool) error {
	change := &pb.Entity{}
	if entityID != "" {
		change.Id = entityID
	}
	activation := buildGRPCActivation(ec, flags, change)
	v := pe.evalChain(rules, activation, 0)
	return verdictToError(v, proc, ec.peer)
}

func newIsFlags() map[string]bool {
	return map[string]bool{
		"http": false, "grpc": false, "local": false, "builtin": false, "federation": false,
		"read": false, "write": false,
		"get": false, "list": false, "watch": false,
		"push": false, "create": false, "update": false, "replace": false,
		"expire": false, "task": false, "reset": false, "upload": false,
		"changehistory": false, "load": false,
		"stream": false,
	}
}

// isFlags and isReadFlags set only operation flags; scope (local/builtin/
// federation) is stamped centrally in buildActivation from the eval context.
func isFlags(op string) map[string]bool {
	f := newIsFlags()
	f["grpc"] = true
	f["write"] = true
	f[op] = true
	return f
}

func isReadFlags(proc string) map[string]bool {
	f := newIsFlags()
	f["grpc"] = true
	f["read"] = true
	switch proc {
	case _goconnect.WorldServiceListEntitiesProcedure,
		// recorded history lists entities too, including expired ones: a
		// policy that restricts listing must cover it
		_goconnect.HistoryServiceReplayProcedure,
		_goconnect.HistoryServiceLanesProcedure,
		_goconnect.HistoryServiceRangeProcedure,
		_goconnect.HistoryServiceHistogramProcedure:
		f["list"] = true
	case _goconnect.WorldServiceWatchEntitiesProcedure:
		f["watch"] = true
	case _goconnect.WorldServiceGetEntityProcedure,
		_goconnect.WorldServiceGetLocalNodeProcedure:
		f["get"] = true
	case _goconnect.WorldServiceHardResetProcedure,
		_goconnect.WorldServiceLoadMissionProcedure,
		_goconnect.HistoryServiceClearProcedure:
		f["read"] = false
		f["write"] = true
		f["reset"] = true
		f["load"] = proc == _goconnect.WorldServiceLoadMissionProcedure
		// deleting the recorded history changes it, as an import does
		f["changehistory"] = proc == _goconnect.HistoryServiceClearProcedure
	case _goconnect.ArtifactServiceUploadArtifactProcedure:
		f["read"] = false
		f["write"] = true
		f["upload"] = true
	}
	return f
}

func buildHTTPActivation(ec evalCtx, method, path string) map[string]any {
	isRead := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
	f := newIsFlags()
	f["http"] = true
	f["read"] = isRead
	f["write"] = !isRead
	f["get"] = method == http.MethodGet
	// merging an upload into the recorded history rewrites it: gated like
	// LoadMission (reset), and nameable on its own, with deleting the
	// history (HistoryService.Clear)
	if method == http.MethodPost && path == historyImportPath {
		f["reset"], f["changehistory"] = true, true
	}
	// the recorded history lists entities, expired ones included: as the
	// HistoryService reads
	if path == historyExportPath {
		f["list"] = true
	}
	a := buildActivation(ec, f, &pb.Entity{})
	a["method"] = method
	a["path"] = path
	return a
}

func buildGRPCActivation(ec evalCtx, flags map[string]bool, change *pb.Entity) map[string]any {
	if change == nil {
		change = &pb.Entity{}
	}
	return buildActivation(ec, flags, change)
}

// buildActivation assembles the CEL activation shared by HTTP and gRPC checks.
func buildActivation(ec evalCtx, flags map[string]bool, change *pb.Entity) map[string]any {
	// Scope flags are authoritative from the eval context, so every caller
	// agrees on locality/builtin/federation regardless of how it built `flags`.
	flags["local"] = ec.local
	flags["builtin"] = ec.builtin
	flags["federation"] = ec.federation
	// actor.plugin.actors is always a list, so a rule can test membership
	// without guarding against an actor that claims nothing.
	actors := ec.claimedActors
	if actors == nil {
		actors = []string{}
	}
	return map[string]any{
		"source": map[string]any{
			"address": ec.peer.address,
			"port":    ec.peer.port,
			"builtin": ec.builtinName,
			"node":    ec.federationNode,
		},
		"actor": map[string]any{
			"id":     ec.actor,
			"plugin": map[string]any{"actors": actors},
		},
		"is":        flags,
		"method":    "",
		"path":      "",
		"component": "",
		"change":    change,
	}
}

// maxDeferDepth bounds nested Defer jumps before failing closed (cycle guard).
const maxDeferDepth = 5

func (pe *PolicyEvaluator) evalChain(rules []compiledRule, activation map[string]any, depth int) policyVerdict {
	for _, rule := range rules {
		if rule.action == pb.PolicyAction_PolicyActionDefer {
			if v := pe.evalDefer(rule, activation, depth); v != verdictNone {
				return v
			}
			continue
		}
		if !ruleMatches(rule, activation) {
			continue
		}
		switch rule.action {
		case pb.PolicyAction_PolicyActionAllow:
			return verdictAllow
		case pb.PolicyAction_PolicyActionDeny:
			return verdictDeny
		case pb.PolicyAction_PolicyActionLog:
			slog.Info("policy log",
				"source", activation["source"],
				"is", activation["is"],
			)
			continue
		}
	}
	return verdictNone
}

// evalDefer resolves a Defer: its CEL names the target entity whose policy chain
// to jump to (empty = no jump). A non-string result, an eval error, or an id
// naming no entity fails closed. An existing entity with no policy, or whose
// chain reaches no verdict, returns to the calling chain.
func (pe *PolicyEvaluator) evalDefer(rule compiledRule, activation map[string]any, depth int) policyVerdict {
	if depth >= maxDeferDepth {
		slog.Warn("policy defer depth exceeded", "cel", rule.celExpr, "depth", depth)
		return verdictDeny
	}
	if rule.program == nil {
		return verdictNone
	}
	out, _, err := rule.program.Eval(activation)
	if err != nil {
		slog.Warn("policy defer CEL eval error", "cel", rule.celExpr, "error", err)
		return verdictDeny
	}
	target, ok := out.Value().(string)
	if !ok {
		slog.Warn("policy defer target is not an entity id", "cel", rule.celExpr)
		return verdictDeny
	}
	if target == "" {
		return verdictNone
	}
	entityRules, exists := pe.entityPolicy(target)
	if !exists {
		slog.Warn("policy defer target names no entity", "cel", rule.celExpr, "target", target)
		return verdictDeny
	}
	if len(entityRules) == 0 {
		return verdictNone
	}
	return pe.evalChain(entityRules, activation, depth+1)
}

// entityPolicy returns the compiled policy chain of an entity and whether the
// entity exists at all. An existing entity with no PolicyComponent returns
// (nil, true); a missing entity returns (nil, false).
func (pe *PolicyEvaluator) entityPolicy(entityID string) ([]compiledRule, bool) {
	pe.world.l.RLock()
	defer pe.world.l.RUnlock()

	es, ok := pe.world.head[entityID]
	if !ok {
		return nil, false
	}
	pc := es.entity.GetPolicy()
	if pc == nil {
		return nil, true
	}
	return pe.compileChain(pc), true
}

func ruleMatches(rule compiledRule, activation map[string]any) bool {
	if rule.program == nil {
		return true
	}
	out, _, err := rule.program.Eval(activation)
	if err != nil {
		slog.Warn("policy CEL eval error", "cel", rule.celExpr, "error", err)
		return rule.action == pb.PolicyAction_PolicyActionDeny
	}
	v, ok := out.Value().(bool)
	return ok && v
}

func verdictToError(v policyVerdict, proc string, peer peerContext) error {
	if v == verdictDeny {
		slog.Warn("policy denied", "source", peer.address, "procedure", proc)
		return connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("policy denied %s", proc))
	}
	return nil
}
