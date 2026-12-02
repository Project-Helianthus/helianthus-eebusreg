package base

import (
	"context"
	"testing"

	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestCallBoundSettingDispatchFencesTheRetainedCut(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	port := &callBoundSettingPort{}
	session := newOutputSession(port)
	cut := &settingCut{}
	session.current.Store(cut)
	dispatch := settingDispatch{ScopedOperations: port, session: session, cut: cut}
	result, err := dispatch.InvokeCallBound(ctx, semdriver.OperationRequest{})
	if err != nil || result.Delivery != operation.DeliverySent || port.calls != 1 {
		t.Fatalf("current cut did not dispatch: %+v %v", result, err)
	}
	session.current.Store(&settingCut{})
	result, err = dispatch.InvokeCallBound(ctx, semdriver.OperationRequest{})
	if err != nil || result.Delivery != operation.DeliveryNotSent || result.Reason != settingTargetReason || port.calls != 1 {
		t.Fatalf("superseded cut reached owner: %+v %v", result, err)
	}
}

type callBoundSettingPort struct {
	semdriver.ScopedOperations
	calls int
}

func (p *callBoundSettingPort) InvokeCallBound(context.Context, semdriver.OperationRequest) (semdriver.OperationResult, error) {
	p.calls++
	return semdriver.OperationResult{Status: "protocol_ack", Delivery: operation.DeliverySent}, nil
}
