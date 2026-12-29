package eebusfacade

import (
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

type heatingDevicePlan struct {
	circuits, zones, rooms []uint
	change                 func(entity uint, data any)
}

type heatingRig struct {
	*useCaseRig
}

func (rig heatingRig) serve(t *testing.T, address uint, entityType spinemodel.EntityTypeType,
	features map[spinemodel.FeatureTypeType]map[spinemodel.FunctionType]any, change func(uint, any),
) {
	t.Helper()
	entity := spine.NewEntityRemote(rig.peer, entityType, []spinemodel.AddressEntityType{spinemodel.AddressEntityType(address)})
	rig.peer.AddEntity(entity)
	var events []spineapi.EventPayload
	number := uint(10)
	for featureType, functions := range features {
		feature := spine.NewFeatureRemote(number, entity, featureType, spinemodel.RoleTypeServer)
		number++
		var operations []spinemodel.FunctionPropertyType
		for function := range functions {
			operations = append(operations, spinemodel.FunctionPropertyType{
				Function:           util.Ptr(function),
				PossibleOperations: &spinemodel.PossibleOperationsType{Read: &spinemodel.PossibleOperationsReadType{}},
			})
		}
		feature.SetOperations(operations)
		entity.AddFeature(feature)
		for function, data := range functions {
			if change != nil {
				change(address, data)
			}
			event := addressedUseCaseEvent(rig.ski, rig.peer, entity, function, data, spinemodel.CmdClassifierTypeReply)
			event.Feature = feature
			events = append(events, event)
		}
	}
	for _, event := range events {
		rig.useCases.HandleEvent(event)
	}
}

func heatingScaledNumber(tenths int64) *spinemodel.ScaledNumberType {
	number, scale := spinemodel.NumberType(tenths), spinemodel.ScaleType(-1)
	return &spinemodel.ScaledNumberType{Number: &number, Scale: &scale}
}

func heatingTestMeasurement(
	commodity spinemodel.CommodityTypeType, scope spinemodel.ScopeTypeType, tenths int64,
) map[spinemodel.FunctionType]any {
	id := spinemodel.MeasurementIdType(2)
	return map[spinemodel.FunctionType]any{
		spinemodel.FunctionTypeMeasurementDescriptionListData: &spinemodel.MeasurementDescriptionListDataType{
			MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{{
				MeasurementId: &id, CommodityType: util.Ptr(commodity), ScopeType: util.Ptr(scope),
				MeasurementType: util.Ptr(spinemodel.MeasurementTypeTypeTemperature),
				Unit:            util.Ptr(spinemodel.UnitOfMeasurementTypedegC),
			}},
		},
		spinemodel.FunctionTypeMeasurementListData: &spinemodel.MeasurementListDataType{
			MeasurementData: []spinemodel.MeasurementDataType{{MeasurementId: &id, Value: heatingScaledNumber(tenths)}},
		},
	}
}

func heatingTestSystemFunction(
	functionType spinemodel.HvacSystemFunctionTypeType, mode spinemodel.HvacOperationModeIdType, overrun bool,
) map[spinemodel.FunctionType]any {
	id := spinemodel.HvacSystemFunctionIdType(3)
	on, off := spinemodel.HvacOperationModeIdType(1), spinemodel.HvacOperationModeIdType(2)
	data := map[spinemodel.FunctionType]any{
		spinemodel.FunctionTypeHvacSystemFunctionDescriptionListData: &spinemodel.HvacSystemFunctionDescriptionListDataType{
			HvacSystemFunctionDescriptionData: []spinemodel.HvacSystemFunctionDescriptionDataType{{
				SystemFunctionId: &id, SystemFunctionType: util.Ptr(functionType),
			}},
		},
		spinemodel.FunctionTypeHvacOperationModeDescriptionListData: &spinemodel.HvacOperationModeDescriptionListDataType{
			HvacOperationModeDescriptionData: []spinemodel.HvacOperationModeDescriptionDataType{
				{OperationModeId: &on, OperationModeType: util.Ptr(spinemodel.HvacOperationModeTypeTypeOn)},
				{OperationModeId: &off, OperationModeType: util.Ptr(spinemodel.HvacOperationModeTypeTypeOff)},
			},
		},
		spinemodel.FunctionTypeHvacSystemFunctionOperationModeRelationListData: &spinemodel.HvacSystemFunctionOperationModeRelationListDataType{
			HvacSystemFunctionOperationModeRelationData: []spinemodel.HvacSystemFunctionOperationModeRelationDataType{{
				SystemFunctionId: &id, OperationModeId: []spinemodel.HvacOperationModeIdType{on, off},
			}},
		},
		spinemodel.FunctionTypeHvacSystemFunctionListData: &spinemodel.HvacSystemFunctionListDataType{
			HvacSystemFunctionData: []spinemodel.HvacSystemFunctionDataType{{
				SystemFunctionId: &id, CurrentOperationModeId: &mode,
				IsOperationModeIdChangeable: util.Ptr(false), IsOverrunActive: util.Ptr(true),
			}},
		},
	}
	if overrun {
		data[spinemodel.FunctionTypeHvacOverrunDescriptionListData] = &spinemodel.HvacOverrunDescriptionListDataType{
			HvacOverrunDescriptionData: []spinemodel.HvacOverrunDescriptionDataType{{
				OverrunId: util.Ptr(spinemodel.HvacOverrunIdType(0)), OverrunType: util.Ptr(spinemodel.HvacOverrunTypeTypeOneTimeDhw),
				AffectedSystemFunctionId: []spinemodel.HvacSystemFunctionIdType{id},
			}},
		}
	}
	return data
}

func newHeatingRig(t *testing.T, plan heatingDevicePlan) heatingRig {
	t.Helper()
	rig := heatingRig{newUseCaseRig(t, "heating", strings.Repeat("a", 40), 90, nil)}
	for _, address := range plan.circuits {
		rig.serve(t, address, spinemodel.EntityTypeTypeDHWCircuit, map[spinemodel.FeatureTypeType]map[spinemodel.FunctionType]any{
			spinemodel.FeatureTypeTypeMeasurement: heatingTestMeasurement(
				spinemodel.CommodityTypeTypeDomestichotwater, spinemodel.ScopeTypeTypeDhwTemperature, 485),
			spinemodel.FeatureTypeTypeSetpoint: {
				spinemodel.FunctionTypeSetpointDescriptionListData: &spinemodel.SetpointDescriptionListDataType{
					SetpointDescriptionData: []spinemodel.SetpointDescriptionDataType{{
						SetpointId: util.Ptr(spinemodel.SetpointIdType(4)), ScopeType: util.Ptr(spinemodel.ScopeTypeTypeDhwTemperature),
						Unit:         util.Ptr(spinemodel.UnitOfMeasurementTypedegC),
						SetpointType: util.Ptr(spinemodel.SetpointTypeTypeValueAbsolute),
					}},
				},
				spinemodel.FunctionTypeSetpointListData: &spinemodel.SetpointListDataType{
					SetpointData: []spinemodel.SetpointDataType{{
						SetpointId: util.Ptr(spinemodel.SetpointIdType(4)), Value: heatingScaledNumber(500),
					}},
				},
			},
			spinemodel.FeatureTypeTypeHvac: heatingTestSystemFunction(spinemodel.HvacSystemFunctionTypeTypeDhw, 1, true),
		}, plan.change)
	}
	for _, address := range plan.zones {
		label := spinemodel.LabelType("synthetic label")
		rig.serve(t, address, spinemodel.EntityTypeTypeHeatingZone, map[spinemodel.FeatureTypeType]map[spinemodel.FunctionType]any{
			spinemodel.FeatureTypeTypeDeviceClassification: {
				spinemodel.FunctionTypeDeviceClassificationUserData: &spinemodel.DeviceClassificationUserDataType{UserLabel: &label},
			},
		}, plan.change)
	}
	for _, address := range plan.rooms {
		rig.serve(t, address, spinemodel.EntityTypeTypeHvacRoom, map[spinemodel.FeatureTypeType]map[spinemodel.FunctionType]any{
			spinemodel.FeatureTypeTypeMeasurement: heatingTestMeasurement(
				spinemodel.CommodityTypeTypeAir, spinemodel.ScopeTypeTypeRoomAirTemperature, 200+int64(address)),
			spinemodel.FeatureTypeTypeHvac: heatingTestSystemFunction(
				spinemodel.HvacSystemFunctionTypeTypeHeating, spinemodel.HvacOperationModeIdType(1+address%2), false),
		}, plan.change)
	}
	rig.serve(t, 40, spinemodel.EntityTypeTypeTemperatureSensor, map[spinemodel.FeatureTypeType]map[spinemodel.FunctionType]any{
		spinemodel.FeatureTypeTypeMeasurement: heatingTestMeasurement(
			spinemodel.CommodityTypeTypeAir, spinemodel.ScopeTypeTypeOutsideAirTemperature, 75),
	}, plan.change)
	return rig
}

func (rig heatingRig) values() map[string]string {
	published := map[string]string{}
	for _, value := range rig.useCases.qualifiedReadings(rig.observation(true)).Heating {
		published[fmt.Sprint(value.Entity, value.Field)] = value.Text
	}
	return published
}

func TestQualifiedHeatingPairsZonesWithRoomsInEntityOrder(t *testing.T) {
	got := newHeatingRig(t, heatingDevicePlan{circuits: []uint{1}, zones: []uint{12, 3}, rooms: []uint{13, 6}}).values()
	want := map[string]string{
		"[1]dhw_temperature": "485e-1", "[1]dhw_temperature_setpoint": "500e-1", "[1]dhw_mode": "on",
		"[1]operation_mode_changeable": "false", "[1]one_time_dhw": "true",
		"[40]outdoor_air_temperature": "75e-1",
		"[3]name":                     "Zone 1", "[3]air_temperature": "206e-1", "[3]zone_mode": "on", "[3]operation_mode_changeable": "false",
		"[12]name": "Zone 2", "[12]air_temperature": "213e-1", "[12]zone_mode": "off", "[12]operation_mode_changeable": "false",
		"[6]room_air_temperature": "206e-1", "[6]room_mode": "on", "[6]operation_mode_changeable": "false",
		"[13]room_air_temperature": "213e-1", "[13]room_mode": "off", "[13]operation_mode_changeable": "false",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("heating values\n got %q\nwant %q", got, want)
	}
}

func TestQualifiedHeatingWithUnequalZoneAndRoomCountsKeepsRoomReadings(t *testing.T) {
	for name, plan := range map[string]heatingDevicePlan{
		"more zones": {circuits: []uint{1}, zones: []uint{3, 12}, rooms: []uint{6}},
		"more rooms": {circuits: []uint{1}, zones: []uint{3}, rooms: []uint{6, 13}},
	} {
		t.Run(name, func(t *testing.T) {
			got := newHeatingRig(t, plan).values()
			want := map[string]string{
				"[1]dhw_temperature": "485e-1", "[1]dhw_temperature_setpoint": "500e-1", "[1]dhw_mode": "on",
				"[1]operation_mode_changeable": "false", "[1]one_time_dhw": "true",
				"[40]outdoor_air_temperature": "75e-1",
				"[6]room_air_temperature":     "206e-1", "[6]room_mode": "on", "[6]operation_mode_changeable": "false",
			}
			if len(plan.rooms) == 2 {
				want["[13]room_air_temperature"] = "213e-1"
				want["[13]room_mode"] = "off"
				want["[13]operation_mode_changeable"] = "false"
			}
			if !maps.Equal(got, want) {
				t.Fatalf("heating values\n got %q\nwant %q", got, want)
			}
		})
	}
}

func TestQualifiedHeatingWithholdsAmbiguousAndMismatchedSources(t *testing.T) {
	complete := []string{"dhw_temperature", "dhw_temperature_setpoint", "dhw_mode", "operation_mode_changeable", "one_time_dhw"}
	for name, test := range map[string]struct {
		circuits []uint
		change   func(any)
		withheld []string
	}{
		"two hot water circuits": {circuits: []uint{1, 2}, withheld: complete},
		"measurement scope": {withheld: []string{"dhw_temperature"}, change: func(data any) {
			if list, ok := data.(*spinemodel.MeasurementDescriptionListDataType); ok {
				list.MeasurementDescriptionData[0].ScopeType = util.Ptr(spinemodel.ScopeTypeTypeRoomAirTemperature)
			}
		}},
		"measurement commodity": {withheld: []string{"dhw_temperature"}, change: func(data any) {
			if list, ok := data.(*spinemodel.MeasurementDescriptionListDataType); ok {
				list.MeasurementDescriptionData[0].CommodityType = util.Ptr(spinemodel.CommodityTypeTypeAir)
			}
		}},
		"measurement unit": {withheld: []string{"dhw_temperature"}, change: func(data any) {
			if list, ok := data.(*spinemodel.MeasurementDescriptionListDataType); ok {
				list.MeasurementDescriptionData[0].Unit = util.Ptr(spinemodel.UnitOfMeasurementTypeW)
			}
		}},
		"measurement identifier": {withheld: []string{"dhw_temperature"}, change: func(data any) {
			if list, ok := data.(*spinemodel.MeasurementListDataType); ok {
				list.MeasurementData[0].MeasurementId = util.Ptr(spinemodel.MeasurementIdType(8))
			}
		}},
		"setpoint identifier": {withheld: []string{"dhw_temperature_setpoint"}, change: func(data any) {
			if list, ok := data.(*spinemodel.SetpointListDataType); ok {
				list.SetpointData[0].SetpointId = util.Ptr(spinemodel.SetpointIdType(8))
			}
		}},
		"setpoint scope": {withheld: []string{"dhw_temperature_setpoint"}, change: func(data any) {
			if list, ok := data.(*spinemodel.SetpointDescriptionListDataType); ok {
				list.SetpointDescriptionData[0].ScopeType = util.Ptr(spinemodel.ScopeTypeTypeRoomAirTemperature)
			}
		}},
		"system function identifier": {
			withheld: []string{"dhw_mode", "operation_mode_changeable", "one_time_dhw"},
			change: func(data any) {
				if list, ok := data.(*spinemodel.HvacSystemFunctionListDataType); ok {
					list.HvacSystemFunctionData[0].SystemFunctionId = util.Ptr(spinemodel.HvacSystemFunctionIdType(8))
				}
			},
		},
		"mode outside the relation": {withheld: []string{"dhw_mode"}, change: func(data any) {
			if list, ok := data.(*spinemodel.HvacSystemFunctionOperationModeRelationListDataType); ok {
				list.HvacSystemFunctionOperationModeRelationData[0].OperationModeId = []spinemodel.HvacOperationModeIdType{2}
			}
		}},
		"overrun of another function": {withheld: []string{"one_time_dhw"}, change: func(data any) {
			if list, ok := data.(*spinemodel.HvacOverrunDescriptionListDataType); ok {
				list.HvacOverrunDescriptionData[0].AffectedSystemFunctionId = []spinemodel.HvacSystemFunctionIdType{8}
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			circuits := test.circuits
			if circuits == nil {
				circuits = []uint{1}
			}
			got := newHeatingRig(t, heatingDevicePlan{circuits: circuits, change: func(entity uint, data any) {
				if entity == 1 && test.change != nil {
					test.change(data)
				}
			}}).values()
			for _, field := range complete {
				_, published := got["[1]"+field]
				withheld := strings.Contains(" "+strings.Join(test.withheld, " ")+" ", " "+field+" ")
				if published == withheld {
					t.Errorf("%s published = %t, want %t in %q", field, published, !withheld, got)
				}
			}
		})
	}
}

func TestQualifiedHeatingDoesNotCrossConnections(t *testing.T) {
	rig := newHeatingRig(t, heatingDevicePlan{circuits: []uint{1}, zones: []uint{3}, rooms: []uint{6}})
	if len(rig.values()) == 0 {
		t.Fatal("no heating value on the connection that delivered the data")
	}
	rig.sessions.set(2, true)
	if got := rig.values(); len(got) != 0 {
		t.Fatalf("a new connection published values of the previous one: %q", got)
	}
}

// sensor serves one temperature sensor. An empty scope or commodity is left out
// of the description, as an equipment sensor does.
func (rig heatingRig) sensor(t *testing.T, address uint, commodity spinemodel.CommodityTypeType, scope spinemodel.ScopeTypeType,
	tenths int64, change func(any),
) {
	t.Helper()
	data := heatingTestMeasurement(commodity, scope, tenths)
	row := &data[spinemodel.FunctionTypeMeasurementDescriptionListData].(*spinemodel.MeasurementDescriptionListDataType).MeasurementDescriptionData[0]
	if commodity == "" {
		row.CommodityType = nil
	}
	if scope == "" {
		row.ScopeType = nil
	}
	rig.serve(t, address, spinemodel.EntityTypeTypeTemperatureSensor,
		map[spinemodel.FeatureTypeType]map[spinemodel.FunctionType]any{spinemodel.FeatureTypeTypeMeasurement: data},
		func(_ uint, data any) {
			if change != nil {
				change(data)
			}
		})
}

func (rig heatingRig) removeSensor(t *testing.T, address uint) {
	t.Helper()
	entity := rig.peer.RemoveEntityByAddress([]spinemodel.AddressEntityType{spinemodel.AddressEntityType(address)})
	if entity == nil {
		t.Fatalf("no sensor %d to remove", address)
	}
	rig.useCases.HandleEvent(spineapi.EventPayload{
		Ski: rig.ski, EventType: spineapi.EventTypeEntityChange, ChangeType: spineapi.ElementChangeRemove,
		Device: rig.peer, Entity: entity,
	})
}

func (rig heatingRig) sensorValues() []heatingValue {
	var found []heatingValue
	for _, value := range rig.useCases.qualifiedReadings(rig.observation(true)).Heating {
		if value.EntityType == string(spinemodel.EntityTypeTypeTemperatureSensor) || value.Field == "outdoor_air_temperature" {
			found = append(found, value)
		}
	}
	return found
}

func (rig heatingRig) requireOutdoor(t *testing.T, label string, address uint64, text string) {
	t.Helper()
	got := rig.sensorValues()
	if text == "" {
		if len(got) != 0 {
			t.Fatalf("%s: sensor values %+v, want none", label, got)
		}
		return
	}
	index, _ := rig.sessions.get(rig.ski)
	want := heatingValue{
		Device: rig.address, Entity: []uint64{address}, EntityType: "TemperatureSensor", Field: "outdoor_air_temperature",
		Text: text, Unit: "degC", Feature: 10, Selector: 2, Generation: index, ObservedAt: rig.clock.Now(), Carrier: "reply",
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("%s: sensor values\n got %+v\nwant %+v", label, got, want)
	}
}

const (
	noScope     = spinemodel.ScopeTypeType("")
	noCommodity = spinemodel.CommodityTypeType("")
	outsideAir  = spinemodel.ScopeTypeTypeOutsideAirTemperature
	sensorAir   = spinemodel.CommodityTypeTypeAir
)

func TestQualifiedHeatingReadsTheOutdoorSensorBesideEquipmentSensors(t *testing.T) {
	rig := newHeatingRig(t, heatingDevicePlan{})
	rig.requireOutdoor(t, "outdoor sensor alone", 40, "75e-1")
	rig.sensor(t, 20, sensorAir, noScope, 220, nil)
	rig.requireOutdoor(t, "beside a terminal unit", 40, "75e-1")
	rig.sensor(t, 50, noCommodity, spinemodel.ScopeTypeTypeFlowTemperature, 400, nil)
	rig.requireOutdoor(t, "beside a terminal unit and a heat generator", 40, "75e-1")
	rig.removeSensor(t, 40)
	rig.requireOutdoor(t, "equipment sensors alone", 0, "")
	rig.sensor(t, 60, sensorAir, outsideAir, 85, nil)
	rig.requireOutdoor(t, "outdoor sensor at another address", 60, "85e-1")
	rig.removeSensor(t, 20)
	rig.removeSensor(t, 50)
	rig.requireOutdoor(t, "equipment sensors withdrawn", 60, "85e-1")
}

func TestQualifiedHeatingWithholdsAmbiguousOutdoorSensors(t *testing.T) {
	withoutValue := func(data any) {
		if list, ok := data.(*spinemodel.MeasurementListDataType); ok {
			list.MeasurementData[0].Value = nil
		}
	}
	inWatts := func(data any) {
		if list, ok := data.(*spinemodel.MeasurementDescriptionListDataType); ok {
			list.MeasurementDescriptionData[0].Unit = util.Ptr(spinemodel.UnitOfMeasurementTypeW)
		}
	}
	describedTwice := func(data any) {
		if list, ok := data.(*spinemodel.MeasurementDescriptionListDataType); ok {
			second := list.MeasurementDescriptionData[0]
			second.MeasurementId = util.Ptr(spinemodel.MeasurementIdType(9))
			list.MeasurementDescriptionData = append(list.MeasurementDescriptionData, second)
		}
	}
	for name, change := range map[string]func(any){
		"with a value": nil, "without a value": withoutValue, "in another unit": inWatts, "described twice": describedTwice,
	} {
		t.Run("second outdoor sensor "+name, func(t *testing.T) {
			rig := newHeatingRig(t, heatingDevicePlan{})
			rig.sensor(t, 20, sensorAir, noScope, 220, nil)
			rig.sensor(t, 50, sensorAir, outsideAir, 95, change)
			rig.requireOutdoor(t, "two outdoor sensors", 0, "")
			rig.removeSensor(t, 50)
			rig.requireOutdoor(t, "second outdoor sensor removed", 40, "75e-1")
		})
	}
	for name, change := range map[string]func(any){
		"without a value": withoutValue, "in another unit": inWatts, "described twice": describedTwice,
	} {
		t.Run("outdoor sensor "+name, func(t *testing.T) {
			rig := newHeatingRig(t, heatingDevicePlan{change: func(entity uint, data any) {
				if entity == 40 {
					change(data)
				}
			}})
			rig.sensor(t, 20, sensorAir, noScope, 220, nil)
			rig.sensor(t, 50, noCommodity, spinemodel.ScopeTypeTypeFlowTemperature, 400, nil)
			rig.requireOutdoor(t, "equipment values remain", 0, "")
		})
	}
}

func TestQualifiedHeatingTakesOutdoorEvidenceOfThisConnection(t *testing.T) {
	rig := newHeatingRig(t, heatingDevicePlan{})
	rig.sensor(t, 50, sensorAir, outsideAir, 95, nil)
	rig.sessions.set(2, true)
	rig.requireOutdoor(t, "new connection", 0, "")
	rig.sensor(t, 60, sensorAir, noScope, 220, nil)
	rig.requireOutdoor(t, "equipment described on the new connection", 0, "")
	rig.sensor(t, 70, sensorAir, outsideAir, 65, nil)
	rig.requireOutdoor(t, "two sensors not yet described on the new connection", 0, "")
	rig.removeSensor(t, 40)
	rig.requireOutdoor(t, "one sensor not yet described on the new connection", 0, "")
	rig.removeSensor(t, 50)
	rig.requireOutdoor(t, "one outdoor sensor described on the new connection", 70, "65e-1")
}

func TestQualifiedHeatingReadsCompleteOutdoorRowFromPartialNotification(t *testing.T) {
	rig := newHeatingRig(t, heatingDevicePlan{})
	rig.sessions.set(2, true)
	entity := rig.peer.Entity([]spinemodel.AddressEntityType{40})
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	data := heatingTestMeasurement(sensorAir, outsideAir, 85)
	values, descriptions := spinemodel.FunctionTypeMeasurementListData, spinemodel.FunctionTypeMeasurementDescriptionListData
	value := addressedUseCaseEvent(rig.ski, rig.peer, entity, values, data[values], spinemodel.CmdClassifierTypeReply)
	value.Feature = feature
	rig.useCases.HandleEvent(value)
	rig.requireOutdoor(t, "value on the new connection without its description", 0, "")

	rows := data[descriptions].(*spinemodel.MeasurementDescriptionListDataType).MeasurementDescriptionData
	row := rows[0]
	rows[0].Unit = nil
	notify := addressedUseCaseEvent(rig.ski, rig.peer, entity, descriptions, data[descriptions], spinemodel.CmdClassifierTypeNotify)
	notify.Feature, notify.FilterPartial = feature, spinemodel.NewFilterTypePartial()
	rig.useCases.HandleEvent(notify)
	rig.requireOutdoor(t, "partial notification with an incomplete row", 0, "")
	notify.Data = &spinemodel.MeasurementDescriptionListDataType{MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{row}}
	rig.useCases.HandleEvent(notify)
	rig.requireOutdoor(t, "complete outdoor row before the full list", 40, "85e-1")

	rig.sensor(t, 20, sensorAir, noScope, 220, nil)
	rig.requireOutdoor(t, "complete outdoor row beside fully described equipment", 40, "85e-1")
	rig.sensor(t, 50, sensorAir, outsideAir, 95, nil)
	rig.requireOutdoor(t, "another outdoor sensor", 0, "")
	rig.removeSensor(t, 50)
	rig.requireOutdoor(t, "competing sensor withdrawn", 40, "85e-1")
	rig.removeSensor(t, 40)
	rig.requireOutdoor(t, "outdoor sensor withdrawn", 0, "")
}

func TestQualifiedHeatingWaitsForEverySensorDescription(t *testing.T) {
	for name, test := range map[string]struct {
		scope   spinemodel.ScopeTypeType
		address uint64
		text    string
	}{
		"second outdoor sensor": {outsideAir, 0, ""},
		"equipment sensor":      {spinemodel.ScopeTypeTypeFlowTemperature, 40, "75e-1"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newHeatingRig(t, heatingDevicePlan{})
			rig.requireOutdoor(t, "outdoor sensor alone", 40, "75e-1")
			data := heatingTestMeasurement(sensorAir, test.scope, 95)
			entity := spine.NewEntityRemote(rig.peer, spinemodel.EntityTypeTypeTemperatureSensor, []spinemodel.AddressEntityType{50})
			feature := spine.NewFeatureRemote(10, entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
			var operations []spinemodel.FunctionPropertyType
			for function := range data {
				operations = append(operations, spinemodel.FunctionPropertyType{
					Function:           util.Ptr(function),
					PossibleOperations: &spinemodel.PossibleOperationsType{Read: &spinemodel.PossibleOperationsReadType{}},
				})
			}
			feature.SetOperations(operations)
			entity.AddFeature(feature)
			rig.peer.AddEntity(entity)
			reply := func(function spinemodel.FunctionType) {
				event := addressedUseCaseEvent(rig.ski, rig.peer, entity, function, data[function], spinemodel.CmdClassifierTypeReply)
				event.Feature = feature
				rig.useCases.HandleEvent(event)
			}
			// describe notifies one row and leaves the other rows of the list open.
			describe := func(id spinemodel.MeasurementIdType, scope spinemodel.ScopeTypeType) {
				row := spinemodel.MeasurementDescriptionDataType{MeasurementId: &id, ScopeType: &scope}
				event := addressedUseCaseEvent(rig.ski, rig.peer, entity, spinemodel.FunctionTypeMeasurementDescriptionListData,
					&spinemodel.MeasurementDescriptionListDataType{MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{row}},
					spinemodel.CmdClassifierTypeNotify)
				event.Feature, event.FilterPartial = feature, spinemodel.NewFilterTypePartial()
				rig.useCases.HandleEvent(event)
			}
			rig.requireOutdoor(t, "no reply of the second sensor", 0, "")
			reply(spinemodel.FunctionTypeMeasurementListData)
			rig.requireOutdoor(t, "value of the second sensor without its description", 0, "")
			describe(7, spinemodel.ScopeTypeTypeReturnTemperature)
			rig.requireOutdoor(t, "one description row of the second sensor", 0, "")
			reply(spinemodel.FunctionTypeMeasurementDescriptionListData)
			rig.requireOutdoor(t, "description of the second sensor", test.address, test.text)
			describe(7, spinemodel.ScopeTypeTypeReturnTemperature)
			rig.requireOutdoor(t, "row added to the full description", test.address, test.text)
			describe(8, outsideAir)
			rig.requireOutdoor(t, "outside air row added to the full description", 0, "")
			rig.removeSensor(t, 50)
			rig.requireOutdoor(t, "second sensor removed", 40, "75e-1")
		})
	}
}

func TestQualifiedHeatingIgnoresSensorsWithoutReadableDescription(t *testing.T) {
	rig := newHeatingRig(t, heatingDevicePlan{})
	bare := spine.NewEntityRemote(rig.peer, spinemodel.EntityTypeTypeTemperatureSensor, []spinemodel.AddressEntityType{50})
	rig.peer.AddEntity(bare)
	rig.requireOutdoor(t, "sensor without a feature", 40, "75e-1")
	bare.AddFeature(spine.NewFeatureRemote(10, bare, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer))
	rig.requireOutdoor(t, "sensor without a readable description", 40, "75e-1")
}
