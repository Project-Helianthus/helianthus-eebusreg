// Package hostsession provides test support for opening a managed registry session.
package hostsession

import (
	"context"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// Open returns the real session delivered to an enabled instance with the supplied descriptor.
func Open(t testing.TB, kind semdriver.DriverKind, key semdriver.InstanceKey, descriptor semdriver.Descriptor) semdriver.Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	factory := &sessionFactory{descriptor: descriptor, kind: kind, ready: make(chan semdriver.Session, 1)}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.eebus", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{{Kind: kind, Instance: key, Enabled: true}},
	}, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := site.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case session := <-factory.ready:
		return session
	default:
		t.Fatal("managed instance did not receive a session")
		return nil
	}
}

type sessionFactory struct {
	descriptor semdriver.Descriptor
	kind       semdriver.DriverKind
	ready      chan semdriver.Session
}

func (f *sessionFactory) Descriptor() semdriver.Descriptor { return f.descriptor }

func (f *sessionFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: f.kind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}

func (f *sessionFactory) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return &sessionReceiver{ready: f.ready}, nil
}

type sessionReceiver struct {
	ready chan<- semdriver.Session
}

func (r *sessionReceiver) Start(_ context.Context, session semdriver.Session) error {
	r.ready <- session
	return nil
}

func (*sessionReceiver) FenceWithdrawal() {}

func (*sessionReceiver) Stop(context.Context) semdriver.CloseReport {
	return semdriver.CloseReport{Confirmed: true}
}
