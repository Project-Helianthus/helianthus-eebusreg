package inverter

import (
	"slices"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestInverterPublishesOnlyChangedMeasurementFunctions(t *testing.T) {
	node, entity := preparedInverter(t, "PV")
	apply := func(hz string) {
		t.Helper()
		facts := []fact{quantityFact("pv.ac.frequency", "", hz, 0, "unit.hertz")}
		if losses, err := Serve(node, "b", facts); err != nil || len(losses) != 0 {
			t.Fatalf("serve losses %v, error %v", losses, err)
		}
	}
	apply("49")

	server := serverFeature(entity, model.FeatureTypeTypeMeasurement)
	wire := &measurementNotices{}
	remote := spine.NewDeviceRemote(entity.Device(), "synthetic-subscriber", wire)
	clientEntity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	remote.AddEntity(clientEntity)
	client := spine.NewFeatureRemote(1, clientEntity, server.Type(), model.RoleTypeClient)
	clientEntity.AddFeature(client)
	if err := entity.Device().SubscriptionManager().AddSubscription(remote, model.SubscriptionManagementRequestCallType{
		ClientAddress: client.Address(), ServerAddress: server.Address(), ServerFeatureType: ptr(server.Type()),
	}); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		hz   string
		want []model.FunctionType
	}{{"49", nil}, {"51", []model.FunctionType{model.FunctionTypeMeasurementListData}}, {"49", []model.FunctionType{model.FunctionTypeMeasurementListData}}} {
		wire.functions = nil
		apply(step.hz)
		if !slices.Equal(wire.functions, step.want) {
			t.Fatalf("frequency %s sent %v, want %v", step.hz, wire.functions, step.want)
		}
	}
}

func TestInverterPartialParameterComparisonUsesBothKeyFields(t *testing.T) {
	const function = model.FunctionTypeElectricalConnectionParameterDescriptionListData
	base := model.ElectricalConnectionParameterDescriptionDataType{
		ElectricalConnectionId: ptr(model.ElectricalConnectionIdType(1)),
		ParameterId:            ptr(model.ElectricalConnectionParameterIdType(1)),
		ScopeType:              ptr(model.ScopeTypeType("acPower")),
	}
	otherConnection := base
	otherConnection.ElectricalConnectionId = ptr(model.ElectricalConnectionIdType(2))
	otherConnection.ScopeType = ptr(model.ScopeTypeType("acVoltage"))
	otherParameter := base
	otherParameter.ParameterId = ptr(model.ElectricalConnectionParameterIdType(2))
	otherParameter.ScopeType = ptr(model.ScopeTypeType("acCurrent"))

	list := func(rows ...model.ElectricalConnectionParameterDescriptionDataType) *model.ElectricalConnectionParameterDescriptionListDataType {
		return &model.ElectricalConnectionParameterDescriptionListDataType{ElectricalConnectionParameterDescriptionData: rows}
	}
	stored := list(model.SortData([]model.ElectricalConnectionParameterDescriptionDataType{base, otherConnection, otherParameter})...)
	partial := model.NewFilterTypePartial()
	for _, tc := range []struct {
		name string
		row  model.ElectricalConnectionParameterDescriptionDataType
	}{
		{"connection ID", otherConnection},
		{"parameter ID", otherParameter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !equalPartialData(function, stored, list(tc.row), partial, nil) {
				t.Fatal("equal keyed row would be written again")
			}
			changed := tc.row
			changed.ScopeType = base.ScopeType
			if equalPartialData(function, stored, list(changed), partial, nil) {
				t.Fatal("comparison skipped a changed row whose data matches the row with the other key")
			}
			if !equalPartialData(function, stored, list(tc.row), partial, nil) {
				t.Fatal("comparison mutated the stored row")
			}
		})
	}
}

type measurementNotices struct {
	spineapi.SenderInterface
	functions []model.FunctionType
}

func (wire *measurementNotices) Notify(_, _ *model.FeatureAddressType, command model.CmdType) (*model.MsgCounterType, error) {
	if command.Function != nil {
		wire.functions = append(wire.functions, *command.Function)
	}
	return nil, nil
}
