package eebusruntime_test

import (
	"context"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/base"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestOutputBindingPowerLimitSecondHost(t *testing.T) {
	binding, fallbacks, cuts, peerWrite := eebusruntime.NewPowerLimitHostFixture(t)
	input := &expiryHostInput{cuts: cuts, pending: make(chan semdriver.SemanticCut), applied: make(chan struct{}, 1)}
	port := &expiryHostPort{calls: make(chan expiryHostCall, 1)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- base.New(binding, true, fallbacks).StartOutput(ctx, input, port) }()
	defer func() {
		cancel()
		<-done
	}()
	waitHostCut(t, ctx, input)
	if binding.RetainedOperations() != port {
		t.Fatal("the normal output feed did not retain its scoped operation port")
	}
	deadline, _ := ctx.Deadline()
	check := func(resource string, snapshot semreg.Snapshot) {
		t.Helper()
		if !peerWrite(resource)() {
			t.Fatalf("owner did not acknowledge %s", resource)
		}
		select {
		case call := <-port.calls:
			capability := snapshot.Capabilities[0]
			request := call.request
			if request.AssetID != snapshot.AssetID || request.BindingID != capability.BindingID ||
				request.CapabilityInstanceID != capability.InstanceID || request.ExpectedDriverGeneration != capability.DriverGeneration ||
				request.ExpectedSourceEpochID != capability.SourceEpochID || request.ExpectedSemanticRevision != snapshot.Revisions.Semantic ||
				request.ExpectedCapabilityRevision != snapshot.Revisions.Capabilities || request.ExpectedCapabilityInstanceRevision != capability.Revision ||
				!call.deadline.Equal(deadline) {
				t.Fatalf("%s dispatched %+v at %v", resource, request, call.deadline)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	const inverter = "resource:inverter:plant"
	check("resource:evse:01", cuts[0].Snapshots[1])
	check(inverter, cuts[0].Snapshots[0])
	stale := peerWrite(inverter)
	select {
	case input.pending <- cuts[1]:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitHostCut(t, ctx, input)
	if stale() || len(port.calls) != 0 {
		t.Fatal("a handler captured before the current cut reached the setting owner")
	}
	check(inverter, cuts[1].Snapshots[0])
}

type hostCut = semdriver.SemanticCut

type expiryHostInput struct {
	cuts    [2]semdriver.SemanticCut
	pending chan semdriver.SemanticCut
	applied chan struct{}
}

func (i *expiryHostInput) Capture(context.Context, semdriver.Filter) (hostCut, error) {
	return i.cuts[0], nil
}

func (i *expiryHostInput) Resume(ctx context.Context, _ semdriver.Cursor, _ semdriver.Filter) (semdriver.Changes, error) {
	i.applied <- struct{}{}
	select {
	case cut := <-i.pending:
		return semdriver.Changes{Commits: []semdriver.SemanticCut{cut}}, nil
	case <-ctx.Done():
		return semdriver.Changes{}, ctx.Err()
	}
}

func (i *expiryHostInput) RetrieveLens(_ context.Context, ref graph.CutRef, _ graph.LensRequest) (graph.LensResult, error) {
	page := graph.LensResult{Cut: ref}
	for _, cut := range i.cuts {
		if cut.Ref.CutID != ref.CutID {
			continue
		}
		for _, snapshot := range cut.Snapshots {
			for _, resource := range snapshot.Resources {
				page.Resources = append(page.Resources, graph.LensResource{AssetID: snapshot.AssetID, Resource: resource})
			}
			page.Services = append(page.Services, snapshot.Services...)
			page.Capabilities = append(page.Capabilities, snapshot.Capabilities...)
		}
	}
	return page, nil
}

func (*expiryHostInput) SumMembers(context.Context, graph.CutRef, graph.LensRequest, semreg.DefinitionRef, semreg.ResourceID) (graph.MemberSum, error) {
	return graph.MemberSum{Withheld: true}, nil
}

type expiryHostPort struct {
	calls chan expiryHostCall
}

type expiryHostCall struct {
	deadline time.Time
	request  semdriver.OperationRequest
}

func (p *expiryHostPort) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	deadline, _ := ctx.Deadline()
	p.calls <- expiryHostCall{deadline: deadline, request: request}
	return semdriver.OperationResult{Status: "protocol_ack"}, nil
}

func (*expiryHostPort) InvokeCallBound(context.Context, semdriver.OperationRequest) (semdriver.OperationResult, error) {
	return semdriver.OperationResult{Status: "protocol_ack"}, nil
}

func waitHostCut(t *testing.T, ctx context.Context, input *expiryHostInput) {
	t.Helper()
	select {
	case <-input.applied:
	case <-ctx.Done():
		t.Fatal("output did not apply the cut", ctx.Err())
	}
}
