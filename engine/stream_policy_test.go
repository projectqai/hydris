package engine

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Under the shipped policy, a stream write can do nothing a push of the same
// entity could not: a device may stream its own samples, but neither Write
// nor a session may write its own policy or authorization.
func TestStreamWriteDefaultPolicy(t *testing.T) {
	const device = "authn.anchor.acme.SN123"
	authz := defaultEntity(t, authzPolicyEntity)
	w := testWorld(map[string]*pb.Entity{
		authzPolicyEntity: authz,
		device: {Id: device, Policy: &pb.PolicyComponent{Rules: []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionDefer, Cel: celStr(`"policy.idevid.device"`)},
		}}},
		"policy.idevid.device": defaultEntity(t, "policy.idevid.device"),
	})
	w.policyEval = NewPolicyEvaluator(w)
	w.policyEval.Rebuild()
	ctx := sbAs(device)

	write1 := func(e *pb.Entity) error {
		_, err := w.Write(ctx, connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{e}}))
		return err
	}
	escalate := func() *pb.Entity {
		return &pb.Entity{Id: device, Policy: &pb.PolicyComponent{Rules: []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionAllow},
		}}}
	}

	// its own samples, and a sample with Controller set, go through
	if err := write1(&pb.Entity{Id: device, Image: &pb.ImageComponent{Data: []byte("x")}}); err != nil {
		t.Fatalf("a device writing its own image: %v", err)
	}
	if err := write1(&pb.Entity{Id: device, Image: &pb.ImageComponent{Data: []byte("y")}, Controller: &pb.Controller{}}); err != nil {
		t.Fatalf("a sample with Controller: %v", err)
	}
	// samples of another entity do not
	if err := write1(&pb.Entity{Id: "cam", Image: &pb.ImageComponent{Data: []byte("x")}}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a device writing another entity's image: got %v", err)
	}

	// a value without a component names no scope: it is rejected, not
	// reconciled unchecked (it would set another entity's Controller, or
	// create an entity)
	for _, e := range []*pb.Entity{
		{Id: "victim", Controller: &pb.Controller{Id: proto.String("evil")}},
		{Id: "made", Lifetime: &pb.Lifetime{Until: timestamppb.New(time.Now().Add(time.Hour))}},
		{Id: "bare"},
	} {
		if err := write1(e); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Write of %v: got %v, want invalid argument", e, err)
		}
		if w.GetHead(e.GetId()) != nil {
			t.Errorf("Write of %v reached head", e)
		}
	}

	// Write of its own policy is denied; with a sample, the value is
	// rejected before policy is asked (a sample is written on its own)
	if err := write1(escalate()); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("Write of its own policy: got %v, want permission denied", err)
	}
	e := escalate()
	e.Image = &pb.ImageComponent{Data: []byte("z")}
	if err := write1(e); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("Write of its own policy with a sample: got %v, want invalid argument", err)
	}
	if err := write1(&pb.Entity{Id: device, Authorization: &pb.AuthorizationComponent{}}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("Write of its own authorization: got %v, want permission denied", err)
	}

	// a session cannot open a write scope on its policy
	open := func(c pb.EntityComponent) (*sbSession, error) {
		sctx, end := context.WithCancelCause(ctx)
		t.Cleanup(func() { end(nil) })
		sess, err := w.openSession(sctx, "test", "", &pb.OpenStream{Write: []*pb.StreamScope{{EntityId: device, Component: c}}}, end)
		if err == nil {
			t.Cleanup(func() { w.closeSession(sess) })
		}
		return sess, err
	}
	if _, err := open(pb.EntityComponent_EntityComponentPolicy); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a session writing its own policy: got %v, want permission denied", err)
	}
	if _, err := open(pb.EntityComponent_EntityComponentAuthorization); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a session writing its own authorization: got %v, want permission denied", err)
	}

	// a session's values are checked as pushes, too: a scope on a
	// component a rule allows does not carry a policy written with it
	sess, err := open(pb.EntityComponent_EntityComponentImage)
	if err != nil {
		t.Fatalf("a session writing its own image: %v", err)
	}
	if _, err := w.sessionWrite(ctx, "", sess, &pb.StreamWriteRequest{Values: []*pb.Entity{{Id: device, Image: &pb.ImageComponent{Data: []byte("s")}}}}); err != nil {
		t.Errorf("a session writing its own image: %v", err)
	}
	if got := w.GetHead(device).GetPolicy().GetRules(); len(got) != 1 || got[0].GetAction() != pb.PolicyAction_PolicyActionDefer {
		t.Errorf("the device's policy changed: %v", got)
	}
}

// A reconciled value written through a stream sees the same rules as a push:
// a rule on has(change.<component>) applies to it, with is.push and is.stream.
func TestStreamWriteCheckedAsPush(t *testing.T) {
	w := testWorld(map[string]*pb.Entity{
		"cam": {Id: "cam"},
		authzPolicyEntity: {Id: authzPolicyEntity, Policy: &pb.PolicyComponent{Rules: []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionDeny, Cel: celStr(`is.push && is.stream && has(change.symbol)`)},
			{Action: pb.PolicyAction_PolicyActionAllow},
		}}},
	})
	w.policyEval = NewPolicyEvaluator(w)
	w.policyEval.Rebuild()
	_, err := w.Write(sbAs("op"), connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{
		{Id: "cam", Symbol: &pb.SymbolComponent{MilStd2525C: "x"}},
	}}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("got %v, want permission denied", err)
	}
	if _, err := w.Write(sbAs("op"), connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{sbFrame("K1")}})); err != nil {
		t.Errorf("a sample: %v", err)
	}
}
