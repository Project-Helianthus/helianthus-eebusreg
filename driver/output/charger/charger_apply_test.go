package charger_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
)

const chargerNodeToken = "00112233445566778899aabbccddeeff"

func TestChargerOutputServedOnEVSE(t *testing.T) {
	// Apply adds the EVSE entity and serves it. It attaches measurement and electrical
	// connection for Monitoring of Power Consumption and device diagnosis for EVSE
	// Commissioning and Configuration on that entity. The monitored unit is the EVSE
	// entity, so the CEM entity gains no feature. MonitoringLoss names device
	// classification and the free-text total, which is not a measurement row.
	binding, node, _ := newChargerBinding(t)
	result := chargerApplyLens("bay")
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	features := binding.ServerFeatures("bay")
	for _, want := range []string{"measurement", "electrical connection", "device diagnosis"} {
		if !chargerHas(features, want) {
			t.Fatalf("missing %s in %v", want, features)
		}
	}
	if chargerHas(features, "load control") {
		t.Fatalf("load control without a current operation %v", features)
	}
	if got := node.ServerFeatures("cem"); len(got) != 0 {
		t.Fatalf("cem features %v", got)
	}
	if !chargerHas(binding.EntityTypes(), "EVSE") {
		t.Fatalf("entities %v", binding.EntityTypes())
	}
	// The free-text total name is not a measurement row, so the total stays a loss.
	gaps := binding.MonitoringLoss("bay")
	if len(gaps) != 2 || gaps[0] != "device classification" || gaps[1] != "total active power" {
		t.Fatalf("monitoring loss %v", gaps)
	}
}

func TestChargerOutputApplyMandatoryElement(t *testing.T) {
	// Apply serves each use case only when its mandatory element is admitted.
	// operating state: absent leaves device diagnosis off the EVSE entity and names the element.
	// total active power: absent leaves measurement and electrical connection off and names the element.
	// missing element: an element the lens also names as missing is not admitted either.
	cases := []struct {
		name    string
		mutate  func(*eebusruntime.LensResult)
		element string
		off     []string
		on      []string
	}{
		{"operating state", func(r *eebusruntime.LensResult) {
			r.Elements = chargerDrop(r.Elements, "operating state")
		}, "operating state", []string{"device diagnosis"}, []string{"measurement", "electrical connection"}},
		{"total active power", func(r *eebusruntime.LensResult) {
			r.Elements = chargerDrop(r.Elements, "total active power")
		}, "total active power", []string{"measurement", "electrical connection"}, []string{"device diagnosis"}},
		{"missing total", func(r *eebusruntime.LensResult) { r.MissingElements = []string{"total active power"} },
			"total active power", []string{"measurement", "electrical connection"}, []string{"device diagnosis"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binding, _, _ := newChargerBinding(t)
			result := chargerApplyLens("bay")
			tc.mutate(&result)
			binding.Apply(result)
			features := binding.ServerFeatures("bay")
			for _, off := range tc.off {
				if chargerHas(features, off) {
					t.Fatalf("%s served in %v", off, features)
				}
			}
			for _, on := range tc.on {
				if !chargerHas(features, on) {
					t.Fatalf("%s missing in %v", on, features)
				}
			}
			gaps := binding.MonitoringLoss("bay")
			if !chargerHas(gaps, tc.element) || !chargerHas(gaps, "device classification") {
				t.Fatalf("monitoring loss %v", gaps)
			}
		})
	}
}

func TestChargerOutputApplyConsumptionLimit(t *testing.T) {
	// Operation fields are name, unit, own capability and converted.
	// admitted: load control is attached and the three refusal strings are absent.
	// name: featuresForOperation compares the name. The unit stays A, so dropping the name comparison attaches load control.
	// unit: featuresForOperation compares the unit, so watts attach no load control.
	// own capability: featuresForOperation requires it.
	// converted: featuresForOperation rejects it.
	// none: a charger without operations attaches no load control.
	// Every case leaves the three refusal strings absent.
	cases := []struct {
		name        string
		operation   *eebusruntime.LensOperation
		loadControl bool
	}{
		{"admitted", &eebusruntime.LensOperation{Name: "evse.operation.set_allocated_current", Unit: "A", OwnCapability: true}, true},
		{"name", &eebusruntime.LensOperation{Name: "active power", Unit: "A", OwnCapability: true}, false},
		{"unit", &eebusruntime.LensOperation{Name: "evse.operation.set_allocated_current", Unit: "W", OwnCapability: true}, false},
		{"own capability", &eebusruntime.LensOperation{Name: "evse.operation.set_allocated_current", Unit: "A"}, false},
		{"converted", &eebusruntime.LensOperation{Name: "evse.operation.set_allocated_current", Unit: "A", OwnCapability: true, Converted: true}, false},
		{"none", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binding, _, _ := newChargerBinding(t)
			result := chargerApplyLens("bay")
			result.UseCase = "Limitation of Power Consumption"
			if tc.operation != nil {
				result.Operations = []eebusruntime.LensOperation{*tc.operation}
			}
			loss := binding.Apply(result)
			for _, refused := range []string{
				"consumption_limit_not_applied",
				"missing operation: active power consumption limit",
				"not called: evse.operation.set_allocated_current",
			} {
				if chargerHas(loss, refused) || chargerHas(binding.MonitoringLoss("bay"), refused) {
					t.Fatalf("refusal %s apply %v monitoring %v", refused, loss, binding.MonitoringLoss("bay"))
				}
			}
			if chargerHas(binding.ServerFeatures("bay"), "load control") != tc.loadControl {
				t.Fatalf("load control=%v features %v", tc.loadControl, binding.ServerFeatures("bay"))
			}
		})
	}
}

func TestChargerOutputApplyEVActor(t *testing.T) {
	// A charger result whose actor is the EV adds the EVSE entity but serves no use case on it.
	// MonitoringLoss names the EV.
	binding, _, _ := newChargerBinding(t)
	result := chargerApplyLens("bay")
	result.Actor = "EV"
	binding.Apply(result)
	if got := binding.ServerFeatures("bay"); len(got) != 0 {
		t.Fatalf("features %v", got)
	}
	if gaps := binding.MonitoringLoss("bay"); len(gaps) != 1 || gaps[0] != "EV" {
		t.Fatalf("monitoring loss %v", gaps)
	}
}

type chargerRuntime struct {
	node       *openedNode
	failLookup int
}

// openedNode is the facade node type. The exported method signature names this alias.
type openedNode = eebusfacade.OutputNode

func (runtime *chargerRuntime) OutputNode() (*openedNode, error) {
	if runtime == nil || runtime.node == nil {
		return nil, errors.New("existing node is unavailable")
	}
	if runtime.failLookup > 0 {
		runtime.failLookup--
		return nil, errors.New("existing node is unavailable")
	}
	return runtime.node, nil
}

func (runtime *chargerRuntime) Start(context.Context) error { return nil }

func (runtime *chargerRuntime) Shutdown() error { return nil }

func (runtime *chargerRuntime) Snapshot() (eebusruntime.SnapshotV1, error) {
	return eebusruntime.SnapshotV1{}, nil
}

func (runtime *chargerRuntime) PairingState() ([]eebusruntime.PairingObservationV1, error) {
	return nil, nil
}

func (runtime *chargerRuntime) FeaturesGet(context.Context, eebusraw.ReadAuthorizationV1, eebusraw.FeaturesGetRequestV1) (eebusraw.FeaturesGetDataV1, *eebusraw.ErrorV1) {
	return eebusraw.FeaturesGetDataV1{}, nil
}

func (runtime *chargerRuntime) FeaturesDataGet(context.Context, eebusraw.ReadAuthorizationV1, eebusraw.FeatureDataGetRequestV1) (eebusraw.FeatureDataGetDataV1, *eebusraw.ErrorV1) {
	return eebusraw.FeatureDataGetDataV1{}, nil
}

var chargerListenPort = 4791

func newChargerBinding(t *testing.T) (*eebusruntime.OutputBinding, *eebusfacade.OutputNode, *eebusservicebridge.Service) {
	t.Helper()
	binding, runtime, service := newChargerBindingRuntime(t)
	return binding, runtime.node, service
}

func newChargerBindingRuntime(t *testing.T) (*eebusruntime.OutputBinding, *chargerRuntime, *eebusservicebridge.Service) {
	t.Helper()
	port := chargerListenPort
	chargerListenPort++
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface:     "fixture-interface",
		ListenPort:    port,
		ListenAddress: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port)),
	}, chargerNodeToken)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Shutdown() })
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &chargerRuntime{node: node}
	binding, err := eebusruntime.NewOutputBinding(runtime, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return binding, runtime, service
}

func chargerApplyLens(resourceID string) eebusruntime.LensResult {
	return eebusruntime.LensResult{
		Family: "charger", ResourceID: resourceID, LensAdmitted: true, RuntimeEnabled: true,
		Elements: []string{
			"total active power", "phase active power", "phase current", "phase voltage", "frequency",
			"session energy", "lifetime energy", "operating state", "charging status", "connection status",
			"fault status", "readiness status",
		},
	}
}

func chargerHas(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func chargerDrop(values []string, drop string) []string {
	var kept []string
	for _, value := range values {
		if value != drop {
			kept = append(kept, value)
		}
	}
	return kept
}
