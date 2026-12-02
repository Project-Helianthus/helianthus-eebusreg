// Package offlinepeer supports in-process native peer replay from the registry tests.
package offlinepeer

import (
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
)

// Native SPINE result codes used by the fixture.
const (
	Accepted        = int(spinemodel.ErrorNumberTypeNoError)
	CommandRejected = int(spinemodel.ErrorNumberTypeCommandRejected)
)

// Runtime wraps a prepared native output service for replay without sockets.
type Runtime struct {
	eebusruntime.Runtime
	node  *eebusfacade.OutputNode
	local spineapi.DeviceLocalInterface
}

// NewRuntime prepares the output service and arranges its cleanup.
func NewRuntime(t *testing.T) *Runtime {
	t.Helper()
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "offline-peer", ListenAddress: netip.MustParseAddrPort("127.0.0.1:4814"), ListenPort: 4814,
	}, "00112233445566778899aabbccddee31")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	return &Runtime{node: node, local: service.LocalDevice()}
}

// HasPowerLimit reports whether the addressed entity announces that native limit.
func (r *Runtime) HasPowerLimit(address string, direction eebusruntime.PowerLimitDirection) bool {
	name := spinemodel.UseCaseNameTypeLimitationOfPowerConsumption
	if nativeDirection(direction) == spinemodel.EnergyDirectionTypeProduce {
		name = spinemodel.UseCaseNameTypeLimitationOfPowerProduction
	}
	return r.node.HasUseCaseSupport(address, spinemodel.UseCaseActorTypeControllableSystem, name)
}

func nativeDirection(direction eebusruntime.PowerLimitDirection) spinemodel.EnergyDirectionType {
	switch direction {
	case eebusruntime.PowerLimitDirectionConsumption:
		return spinemodel.EnergyDirectionTypeConsume
	case eebusruntime.PowerLimitDirectionProduction:
		return spinemodel.EnergyDirectionTypeProduce
	}
	panic("unsupported offline peer direction")
}

// Entity identifies a native entity in the replay topology.
type Entity struct {
	native spineapi.EntityLocalInterface
}

// IsHeatPump checks the entity type announced to the peer.
func (e Entity) IsHeatPump() bool {
	return e.native.EntityType() == spinemodel.EntityTypeTypeHeatPumpAppliance
}

// Start leaves the prepared service offline.
func (*Runtime) Start(context.Context) error { return nil }

// Shutdown leaves teardown to the test cleanup.
func (*Runtime) Shutdown() error { return nil }

// OutputNode supplies the prepared native node to the regular output binding.
func (runtime *Runtime) OutputNode() (*eebusfacade.OutputNode, error) {
	return runtime.node, nil
}

// Snapshot returns the empty inbound view for this output replay.
func (*Runtime) Snapshot() (eebusruntime.SnapshotV1, error) {
	return eebusruntime.SnapshotV1{}, nil
}

// Peer carries the synthetic device, transport and approval observations.
type Peer struct {
	local             spineapi.DeviceLocalInterface
	counter           spinemodel.MsgCounterType
	remote            spineapi.DeviceRemoteInterface
	client            *spinemodel.FeatureAddressType
	replies           wireSink
	observedApprovals map[spineapi.FeatureLocalInterface]*sync.Map
}

type wireSink chan []byte

func (s wireSink) WriteShipMessageWithPayload(message []byte) {
	s <- append([]byte(nil), message...)
}

// GridGuard connects a synthetic grid guard to the prepared native node.
func (r *Runtime) GridGuard(t *testing.T) *Peer {
	local := r.local
	t.Helper()
	replies := make(wireSink, 20)
	remote := spine.NewDeviceRemote(local, "0102030405060708091011121314151617181920", spine.NewSender(replies))
	device := spinemodel.AddressDeviceType("offline-grid-guard")
	addr := spinemodel.EntityAddressType{Device: &device, Entity: []spinemodel.AddressEntityType{1}}
	client := spinemodel.FeatureAddressType{Device: &device, Entity: addr.Entity, Feature: spineutil.Ptr(spinemodel.AddressFeatureType(1))}
	discovery := &spinemodel.NodeManagementDetailedDiscoveryDataType{
		DeviceInformation: &spinemodel.NodeManagementDetailedDiscoveryDeviceInformationType{
			Description: &spinemodel.NetworkManagementDeviceDescriptionDataType{DeviceAddress: &spinemodel.DeviceAddressType{Device: &device}},
		},
		EntityInformation: []spinemodel.NodeManagementDetailedDiscoveryEntityInformationType{{
			Description: &spinemodel.NetworkManagementEntityDescriptionDataType{
				EntityAddress: &addr, EntityType: spineutil.Ptr(spinemodel.EntityTypeTypeGridGuard),
			},
		}},
		FeatureInformation: []spinemodel.NodeManagementDetailedDiscoveryFeatureInformationType{{
			Description: &spinemodel.NetworkManagementFeatureDescriptionDataType{
				FeatureAddress: &client, FeatureType: spineutil.Ptr(spinemodel.FeatureTypeTypeLoadControl), Role: spineutil.Ptr(spinemodel.RoleTypeClient),
			},
		}},
	}
	entities, err := remote.AddEntityAndFeatures(true, discovery)
	if err != nil || len(entities) != 1 {
		t.Fatalf("discover offline grid guard: %v", err)
	}
	remote.UpdateDevice(discovery.DeviceInformation.Description)
	entities[0].UpdateDeviceAddress(*remote.Address())
	local.AddRemoteDeviceForSki(remote.Ski(), remote)
	return &Peer{local: local, remote: remote, client: &client, replies: replies, observedApprovals: make(map[spineapi.FeatureLocalInterface]*sync.Map)}
}

// Entity finds the local native entity at the reported output address.
func (wire *Peer) Entity(t *testing.T, parent, address string) Entity {
	t.Helper()
	var addresses []spinemodel.AddressEntityType
	for _, letter := range []string{parent, address} {
		if letter != "" {
			var value spinemodel.AddressEntityType
			for _, r := range letter {
				value = value*26 + spinemodel.AddressEntityType(r-'a') + 1
			}
			addresses = append(addresses, value+1)
		}
	}
	for _, candidate := range wire.local.Entities() {
		if addr := candidate.Address(); addr != nil && reflect.DeepEqual(addr.Entity, addresses) {
			return Entity{native: candidate}
		}
	}
	t.Fatalf("missing addressed SPINE entity at %v", addresses)
	return Entity{}
}

// Heartbeat publishes the peer heartbeat event for the attached entity.
func (wire *Peer) Heartbeat(entity Entity) {
	feature := entity.native.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceDiagnosis, spinemodel.RoleTypeServer)
	classifier := spinemodel.CmdClassifierTypeNotify
	spine.Events.Publish(spineapi.EventPayload{
		Ski: wire.remote.Ski(), EventType: spineapi.EventTypeDataChange, ChangeType: spineapi.ElementChangeUpdate,
		Device: wire.remote, Entity: wire.remote.Entity(wire.client.Entity), LocalFeature: feature,
		Function: spinemodel.FunctionTypeDeviceDiagnosisHeartbeatData, CmdClassifier: &classifier,
		Data: &spinemodel.DeviceDiagnosisHeartbeatDataType{},
	})
}

// ApprovalTimeout is the native approval interval configured for this fixture.
const ApprovalTimeout = 5 * time.Second

// Target identifies the native limit list element selected by Bind.
type Target struct {
	feature   spineapi.FeatureLocalInterface
	id        *spinemodel.LoadControlLimitIdType
	approvals *sync.Map
}

// Bind installs a native peer binding and resolves the matching limit.
func (wire *Peer) Bind(t *testing.T, entity Entity, direction eebusruntime.PowerLimitDirection) Target {
	t.Helper()
	load, err := server.NewLoadControl(entity.native)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := load.GetLimitDescriptionsForFilter(spinemodel.LoadControlLimitDescriptionDataType{
		LimitDirection: spineutil.Ptr(nativeDirection(direction)), ScopeType: spineutil.Ptr(spinemodel.ScopeTypeTypeActivePowerLimit),
	})
	if err != nil || len(rows) != 1 || rows[0].LimitId == nil {
		t.Fatalf("read addressed limit description: %v, %d rows", err, len(rows))
	}
	feature := entity.native.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer)
	binding := spine.NewNodeManagementBindingRequestCallType(wire.client, feature.Address(), spinemodel.FeatureTypeTypeLoadControl)
	if err := wire.local.BindingManager().AddBinding(wire.remote, *binding.BindingRequest); err != nil {
		t.Fatal(err)
	}
	approvals := wire.observedApprovals[feature]
	if approvals == nil {
		approvals = observeSecondHostApprovals(t, feature)
		wire.observedApprovals[feature] = approvals
	}
	return Target{feature: feature, id: rows[0].LimitId, approvals: approvals}
}

func observeSecondHostApprovals(t *testing.T, feature spineapi.FeatureLocalInterface) *sync.Map {
	t.Helper()
	feature.SetWriteApprovalTimeout(ApprovalTimeout)
	approvals := &sync.Map{}
	if err := feature.AddWriteApprovalCallback(func(msg *spineapi.Message) {
		if counter := msg.RequestHeader.MsgCounter; counter != nil {
			if observer, ok := approvals.LoadAndDelete(*counter); ok {
				observer.(chan time.Time) <- msg.WriteApprovalDeadline
			}
		}
		feature.ApproveOrDenyWrite(msg, spinemodel.ErrorType{ErrorNumber: spinemodel.ErrorNumberTypeNoError})
	}); err != nil {
		t.Fatal(err)
	}
	return approvals
}

// Write sends an addressed SPINE frame and returns its result and approval deadline.
func (wire *Peer) Write(t *testing.T, ctx context.Context, target Target, watts float64, active bool) (int, <-chan time.Time) {
	t.Helper()
	wire.counter++
	counter := wire.counter
	deadline := make(chan time.Time, 1)
	target.approvals.Store(counter, deadline)
	payload := spinemodel.Datagram{Datagram: spinemodel.DatagramType{
		Header: spinemodel.HeaderType{AddressSource: wire.client, AddressDestination: target.feature.Address(), MsgCounter: &counter, CmdClassifier: spineutil.Ptr(spinemodel.CmdClassifierTypeWrite), AckRequest: spineutil.Ptr(true)},
		Payload: spinemodel.PayloadType{Cmd: []spinemodel.CmdType{{LoadControlLimitListData: &spinemodel.LoadControlLimitListDataType{
			LoadControlLimitData: []spinemodel.LoadControlLimitDataType{{LimitId: target.id, IsLimitActive: &active, IsLimitChangeable: spineutil.Ptr(true), Value: spinemodel.NewScaledNumberType(watts), TimePeriod: &spinemodel.TimePeriodType{EndTime: spinemodel.NewAbsoluteOrRelativeTimeTypeFromDuration(30 * time.Second)}}},
		}}}},
	}}
	message, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wire.remote.HandleSpineMesssage(message); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case response := <-wire.replies:
			var reply spinemodel.Datagram
			if err := json.Unmarshal(response, &reply); err != nil {
				t.Fatal(err)
			}
			if ref := reply.Datagram.Header.MsgCounterReference; ref == nil || *ref != counter {
				continue
			}
			for _, command := range reply.Datagram.Payload.Cmd {
				if result := command.ResultData; result != nil && result.ErrorNumber != nil {
					return int(*result.ErrorNumber), deadline
				}
			}
		case <-ctx.Done():
			t.Fatalf("addressed write response: %v", ctx.Err())
		}
	}
}
