package battery

import (
	"reflect"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type limitKey struct {
	name              model.DeviceConfigurationKeyNameType
	specific, general string
	specificElement   string
	generalElement    string
}

var limitKeys = map[string][]limitKey{
	"ElectricalStorage": {
		{"maxAcChargePower", "set_ac_charge_power_limit", "set_charge_limit", "storage.limit.ac_charge_power", "storage.limit.charge_power"},
		{"maxAcDischargePower", "set_ac_discharge_power_limit", "set_discharge_limit", "storage.limit.ac_discharge_power", "storage.limit.discharge_power"},
	},
	"PVESHybrid": {
		{"maxDcChargePower", "set_dc_charge_power_limit", "set_charge_limit", "storage.limit.dc_charge_power", "storage.limit.charge_power"},
		{"maxDcDischargePower", "set_dc_discharge_power_limit", "set_discharge_limit", "storage.limit.dc_discharge_power", "storage.limit.discharge_power"},
	},
}

type limitPeer struct {
	*offlinePeer
	node *eebusfacade.OutputNode
}

func newLimitPeer(t *testing.T, node *eebusfacade.OutputNode) limitPeer {
	t.Helper()
	_, entity := resolveEntity(node, "b")
	peer := limitPeer{remotePeer(serverFeature(entity, "DeviceConfiguration"), "CEM"), node}
	peer.bind(t)
	return peer
}

func serveLimits(t *testing.T, node *eebusfacade.OutputNode, owner route, facts []fact, wantLosses ...string) {
	t.Helper()
	losses, err := ServeControl(node, "b", facts, true, owner)
	if err != nil || !slices.Equal(losses, wantLosses) {
		t.Fatalf("control losses %v error %v, want losses %v", losses, err, wantLosses)
	}
}

// keyNames reads the published descriptions and requires every one to be in watts.
func (p limitPeer) keyNames(t *testing.T) []model.DeviceConfigurationKeyNameType {
	t.Helper()
	p.read(t, model.CmdType{DeviceConfigurationKeyValueDescriptionListData: &model.DeviceConfigurationKeyValueDescriptionListDataType{}})
	var names []model.DeviceConfigurationKeyNameType
	for _, row := range p.reply.DeviceConfigurationKeyValueDescriptionListData.DeviceConfigurationKeyValueDescriptionData {
		if row.KeyName == nil || row.Unit == nil || *row.Unit != "W" || row.ValueType == nil || *row.ValueType != "scaledNumber" {
			t.Fatalf("unexpected limit description %+v", row)
		}
		names = append(names, *row.KeyName)
	}
	return names
}

func (p limitPeer) key(t *testing.T, name model.DeviceConfigurationKeyNameType) model.DeviceConfigurationKeyValueDataType {
	t.Helper()
	p.read(t, model.CmdType{DeviceConfigurationKeyValueDescriptionListData: &model.DeviceConfigurationKeyValueDescriptionListDataType{}})
	id, found := configurationID(p.reply.DeviceConfigurationKeyValueDescriptionListData, name)
	if !found {
		t.Fatalf("key %s unavailable in peer read", name)
	}
	p.read(t, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{}})
	for _, row := range p.reply.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData {
		if row.KeyId != nil && *row.KeyId == id {
			return row
		}
	}
	t.Fatalf("key %s has no value row", name)
	return model.DeviceConfigurationKeyValueDataType{}
}

func (p limitPeer) requireValue(t *testing.T, name model.DeviceConfigurationKeyNameType, watts float64) {
	t.Helper()
	row := p.key(t, name)
	if row.IsValueChangeable == nil || !*row.IsValueChangeable || row.Value == nil || row.Value.ScaledNumber == nil ||
		row.Value.ScaledNumber.GetValue() != watts {
		t.Fatalf("key %s row %+v, want writable %v W", name, row, watts)
	}
}

func (p limitPeer) writeWatts(t *testing.T, name model.DeviceConfigurationKeyNameType, watts model.NumberType) model.ErrorType {
	t.Helper()
	return p.write(t, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{
		DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{
			KeyId: p.key(t, name).KeyId,
			Value: &model.DeviceConfigurationKeyValueValueType{ScaledNumber: &model.ScaledNumberType{Number: &watts, Scale: ptr(model.ScaleType(0))}},
		}},
	}})
}

func TestGeneralLimitsFillTheKeysOfTheInverterType(t *testing.T) {
	for parent, keys := range limitKeys {
		t.Run(parent, func(t *testing.T) {
			node := preparedBattery(t, parent)
			ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
			serveLimits(t, node, controlRoute(ops, "set_charge_limit", "set_discharge_limit"), []fact{
				{Element: "storage.limit.charge_power", Value: quantity("151", 0, watt)},
				{Element: "storage.limit.discharge_power", Value: quantity("152", 0, watt)},
			})
			peer := newLimitPeer(t, node)
			if names := peer.keyNames(t); !slices.Equal(names, []model.DeviceConfigurationKeyNameType{keys[0].name, keys[1].name}) {
				t.Fatalf("published keys %v, want only %s and %s", names, keys[0].name, keys[1].name)
			}
			for index, key := range keys {
				peer.requireValue(t, key.name, float64(151+index))
				ops.requests = nil
				if result := peer.writeWatts(t, key.name, 73); result.ErrorNumber != model.ErrorNumberTypeNoError {
					t.Fatal(result.String())
				}
				requireRequest(t, ops, key.general, []semreg.TypedField{{ID: semreg.DefinitionID(key.generalElement), Value: quantity("73", 0, watt)}})
				peer.requireValue(t, key.name, 73)
			}
		})
	}
}

func TestSpecificLimitTakesPrecedenceOverGeneral(t *testing.T) {
	for parent, keys := range limitKeys {
		for _, key := range keys {
			for _, offer := range []struct {
				name                string
				published, settable bool
			}{{"published_and_settable", true, true}, {"settable", false, true}, {"published", true, false}} {
				t.Run(string(key.name)+"/"+offer.name, func(t *testing.T) {
					node := preparedBattery(t, parent)
					ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
					facts := []fact{{Element: key.generalElement, Value: quantity("151", 0, watt)}}
					capabilities, losses := []string{key.general}, []string{key.specificElement}
					if offer.published {
						facts = append(facts, fact{Element: key.specificElement, Value: quantity("621", 0, watt)})
						losses = nil
					}
					if offer.settable {
						capabilities = append(capabilities, key.specific)
					}
					serveLimits(t, node, controlRoute(ops, capabilities...), facts, losses...)
					peer := newLimitPeer(t, node)
					if names := peer.keyNames(t); !slices.Equal(names, []model.DeviceConfigurationKeyNameType{key.name}) {
						t.Fatalf("published keys %v, want one %s", names, key.name)
					}
					if offer.published {
						peer.requireValue(t, key.name, 621)
					} else if row := peer.key(t, key.name); row.Value != nil {
						t.Fatalf("unknown specific limit shows the general value %+v", row)
					}
					result := peer.writeWatts(t, key.name, 73)
					if !offer.settable {
						// The write never falls back to a limit other than the one shown.
						if result.ErrorNumber != model.ErrorNumberTypeCommandRejected || len(ops.requests) != 0 {
							t.Fatalf("write result %v with %d owner requests", result, len(ops.requests))
						}
						return
					}
					if result.ErrorNumber != model.ErrorNumberTypeNoError {
						t.Fatal(result.String())
					}
					requireRequest(t, ops, key.specific, []semreg.TypedField{{ID: semreg.DefinitionID(key.specificElement), Value: quantity("73", 0, watt)}})
				})
			}
		}
	}
}

func TestLimitKeyFollowsItsSource(t *testing.T) {
	for parent, keys := range limitKeys {
		for _, key := range keys {
			t.Run(string(key.name), func(t *testing.T) {
				node := preparedBattery(t, parent)
				ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
				general, specific := controlRoute(ops, key.general), controlRoute(ops, key.specific)
				serveLimits(t, node, general, []fact{{Element: key.generalElement, Value: quantity("151", 0, watt)}})
				peer := newLimitPeer(t, node)
				id := peer.key(t, key.name).KeyId

				serveLimits(t, node, general, nil)
				peer.requireValue(t, key.name, 151)

				serveLimits(t, node, specific, nil, key.specificElement)
				if row := peer.key(t, key.name); row.Value != nil || !reflect.DeepEqual(row.KeyId, id) {
					t.Fatalf("specific limit without an observation shows %+v", row)
				}
				if result := peer.writeWatts(t, key.name, 73); result.ErrorNumber != model.ErrorNumberTypeNoError {
					t.Fatal(result.String())
				}
				requireRequest(t, ops, key.specific, []semreg.TypedField{{ID: semreg.DefinitionID(key.specificElement), Value: quantity("73", 0, watt)}})

				serveLimits(t, node, general, []fact{{Element: key.generalElement, Value: quantity("157", 0, watt)}})
				peer.requireValue(t, key.name, 157)
				ops.requests = nil
				if result := peer.writeWatts(t, key.name, 79); result.ErrorNumber != model.ErrorNumberTypeNoError {
					t.Fatal(result.String())
				}
				requireRequest(t, ops, key.general, []semreg.TypedField{{ID: semreg.DefinitionID(key.generalElement), Value: quantity("79", 0, watt)}})
			})
		}
	}
}

func TestGeneralLimitWriteReportsOwnerRefusal(t *testing.T) {
	for parent, keys := range limitKeys {
		for _, key := range keys {
			t.Run(string(key.name), func(t *testing.T) {
				node := preparedBattery(t, parent)
				ops := &scopedFixture{result: semdriver.OperationResult{
					Status: "rejected", Delivery: operation.DeliveryNotSent, Reason: "owner refused",
				}}
				serveLimits(t, node, controlRoute(ops, key.general), []fact{{Element: key.generalElement, Value: quantity("151", 0, watt)}})
				peer := newLimitPeer(t, node)
				if result := peer.writeWatts(t, key.name, 73); result.ErrorNumber != model.ErrorNumberTypeCommandRejected {
					t.Fatalf("refused write returned %v", result)
				}
				requireRequest(t, ops, key.general, []semreg.TypedField{{ID: semreg.DefinitionID(key.generalElement), Value: quantity("73", 0, watt)}})
				peer.requireValue(t, key.name, 151)
			})
		}
	}
}
