//go:build vehicle_peer_fixture && !release

package eebusruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func (runtime *runtimeImplementation) UseVehiclePeerFixture(prepare func(Config) (io.Closer, string, func(), error)) error {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.started || runtime.starting != nil || runtime.shutdown {
		return errors.New("vehicle peer fixture requires a stopped runtime before startup")
	}
	runtime.factory = func(_ context.Context, config Config) (runtimeBackend, error) {
		owner, ski, detach, err := prepare(config)
		if err != nil {
			return nil, err
		}
		native, ok := owner.(eebusfacade.Backend)
		if !ok {
			detach()
			return nil, errors.Join(errors.New("vehicle peer fixture requires a prepared output backend"), owner.Close())
		}
		backend := &vehiclePeerFixtureBackend{owner: native, detach: detach}
		backend.snapshot, err = vehiclePeerFixtureSnapshot(ski)
		if err != nil {
			return nil, errors.Join(err, backend.Close())
		}
		return &facadeRuntimeBackend{backend: backend}, nil
	}
	return nil
}

func vehiclePeerFixtureSnapshot(ski string) ([]byte, error) {
	runtimeID, err := eebusraw.RedactID(eebusraw.IDKindPeer, "runtime:"+ski)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	snapshot, err := NewSnapshotV1(SnapshotV1{
		Meta: SnapshotMetaV1{
			Contract: SnapshotContractV1, Runtime: runtimeID, LocalSKI: ski, MaskTier: snapshotMaskTierRawV1,
			CapturedAt: now, DataTimestamp: now,
		},
		Status: RuntimeObservationV1{State: ObservedRuntimeStateV1Starting},
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(snapshot)
}

type vehiclePeerFixtureBackend struct {
	owner    eebusfacade.Backend
	detach   func()
	snapshot []byte
}

func (backend *vehiclePeerFixtureBackend) Run(ctx context.Context, publish func([]byte)) error {
	publish(backend.snapshot)
	<-ctx.Done()
	return nil
}

func (backend *vehiclePeerFixtureBackend) Close() error {
	backend.detach()
	return backend.owner.Close()
}

func (backend *vehiclePeerFixtureBackend) PreparedOutputServiceOwner() io.Closer {
	return backend.owner
}
