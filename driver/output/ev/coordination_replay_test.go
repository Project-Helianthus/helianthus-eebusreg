package ev

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/coordinationtest"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type coordinationResult struct {
	counter model.MsgCounterType
	code    model.ErrorNumberType
}

type coordinationWire struct {
	spineapi.SenderInterface
	results chan coordinationResult
}

func (wire *coordinationWire) ResultSuccess(header *model.HeaderType, _ *model.FeatureAddressType) error {
	wire.results <- coordinationResult{*header.MsgCounter, model.ErrorNumberTypeNoError}
	return nil
}

func (wire *coordinationWire) ResultError(header *model.HeaderType, _ *model.FeatureAddressType, result *model.ErrorType) error {
	wire.results <- coordinationResult{*header.MsgCounter, result.ErrorNumber}
	return nil
}

func TestAddressedUnnumberedTariffWrite(t *testing.T) {
	_, entity := preparedVehicle(t)
	kind := model.FeatureTypeTypeIncentiveTable
	feature := &tariffFeature{
		FeatureLocalInterface: spine.NewFeatureLocal(entity.NextFeatureId(), entity, kind, model.RoleTypeServer),
		entity:                entity,
		descriptions:          map[tariffKey]incentiveRow{{tariff: 2, tier: 1, boundary: 1, incentive: 1}: incentives[1]},
		writable:              map[uint]bool{2: true},
	}
	feature.AddFunctionType(tariffValues, true, true)
	if err := feature.AddWriteApprovalCallback(feature.onWrite); err != nil {
		t.Fatal(err)
	}
	entity.AddFeature(feature)
	committed := &model.IncentiveTableDataType{IncentiveTable: []model.IncentiveTableType{{
		Tariff: &model.TariffDataType{TariffId: ptr(model.TariffIdType(2))},
	}}}
	if err := writeData(feature, tariffValues, committed); err != nil {
		t.Fatal(err)
	}
	wire := &coordinationWire{results: make(chan coordinationResult, 8)}
	client, remote := bindCoordinationReplay(t, entity, feature, kind, wire)

	type ownerCall struct {
		id       semreg.DefinitionID
		args     []semreg.TypedField
		budget   operations.Budget
		actor    string
		scenario string
	}
	calls := make(chan ownerCall, 2)
	feature.owner.Write = func(_ context.Context, definition semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		calls <- ownerCall{definition.ID, args, budget, actor, scenario}
		if err := coordinationtest.ValidateVehicleEffects(definition, args); err != nil {
			return operations.Outcome{}, err
		}
		return operations.Outcome{Reply: operations.ReplyACK}, nil
	}
	table := committed.IncentiveTable[0]
	members := []model.IncentiveTableTierType{{
		Boundary:  []model.TierBoundaryDataType{{LowerBoundaryValue: scaledNumber(0, 0)}},
		Incentive: []model.IncentiveDataType{{Value: scaledNumber(35, 0)}},
	}}
	table.IncentiveSlot = []model.IncentiveTableIncentiveSlotType{
		{Tier: members, TimeInterval: &model.TimeTableDataType{StartTime: &model.AbsoluteOrRecurringTimeType{Relative: model.NewDurationType(0)}}},
		{Tier: members, TimeInterval: &model.TimeTableDataType{
			StartTime: &model.AbsoluteOrRecurringTimeType{Relative: model.NewDurationType(time.Minute)},
			EndTime:   &model.AbsoluteOrRecurringTimeType{Relative: model.NewDurationType(2 * time.Minute)},
		}},
	}
	cmd := model.CmdType{IncentiveTableData: &model.IncentiveTableDataType{IncentiveTable: []model.IncentiveTableType{table}}}
	assertRefusedCoordinationAnnouncements(t, remote, wire, client, feature, cmd, model.UseCaseActorTypeEnergyBroker, model.UseCaseActorTypeEnergyGuard, 3, calls)
	announceCoordinationPeer(t, remote, coordinationAnnouncement(client, model.UseCaseActorTypeEnergyBroker, 3))
	if code := replayCoordinationWrite(t, remote, wire, client, feature, 1, cmd); code != model.ErrorNumberTypeNoError {
		t.Fatalf("grouped tariff wire result = %d", code)
	}
	select {
	case call := <-calls:
		if call.id != "evse.operation."+incentiveOperation || call.actor != "EnergyBroker" || call.scenario != "CEVC-sc3" ||
			call.budget.Absolute.IsZero() || len(call.args) != 3 ||
			call.args[1].Value.Records == nil || len(*call.args[1].Value.Records) != 2 {
			t.Fatalf("unexpected owner call: %+v", call)
		}
	default:
		t.Fatal("wire acknowledged without an owner call")
	}
	table.IncentiveSlot[1].TimeInterval.TimeSlotId = ptr(model.TimeSlotIdType(0))
	if code := replayCoordinationWrite(t, remote, wire, client, feature, 2, cmd); code != model.ErrorNumberTypeCommandRejected {
		t.Fatalf("mixed numbering wire result = %d", code)
	}
	if len(calls) != 0 {
		t.Fatal("mixed numbering reached the owner")
	}
	output := readFeature(t, entity, kind, model.CmdType{IncentiveTableData: &model.IncentiveTableDataType{}})
	if output.IncentiveTableData == nil || len(output.IncentiveTableData.IncentiveTable) != 1 ||
		len(output.IncentiveTableData.IncentiveTable[0].IncentiveSlot) != 0 {
		t.Fatalf("wire write changed committed data before owner publication: %+v", output.IncentiveTableData)
	}
}

func bindCoordinationReplay(t *testing.T, entity spineapi.EntityLocalInterface, feature spineapi.FeatureLocalInterface, kind model.FeatureTypeType, wire spineapi.SenderInterface) (*model.FeatureAddressType, *spine.DeviceRemote) {
	t.Helper()
	remote := spine.NewDeviceRemote(entity.Device(), "synthetic-coordination-peer", wire)
	remote.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &model.DeviceAddressType{Device: ptr(model.AddressDeviceType("synthetic-coordination-peer"))},
	})
	actor := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, actor, kind, model.RoleTypeClient)
	actor.AddFeature(client)
	remote.AddEntity(actor)
	if err := entity.Device().BindingManager().AddBinding(remote, model.BindingManagementRequestCallType{
		ClientAddress: client.Address(), ServerAddress: feature.Address(), ServerFeatureType: ptr(kind),
	}); err != nil {
		t.Fatal(err)
	}
	return client.Address(), remote
}

func coordinationAnnouncement(address *model.FeatureAddressType, actor model.UseCaseActorType, scenario model.UseCaseScenarioSupportType) model.UseCaseInformationDataType {
	return model.UseCaseInformationDataType{Address: address, Actor: &actor, UseCaseSupport: []model.UseCaseSupportType{diagnosisSupport(cevc, scenario)}}
}

func announceCoordinationPeer(t *testing.T, remote spineapi.DeviceRemoteInterface, announcements ...model.UseCaseInformationDataType) {
	t.Helper()
	manager := remote.Entity([]model.AddressEntityType{0}).FeatureOfTypeAndRole(model.FeatureTypeTypeNodeManagement, model.RoleTypeSpecial)
	if _, err := manager.UpdateData(true, model.FunctionTypeNodeManagementUseCaseData,
		&model.NodeManagementUseCaseDataType{UseCaseInformation: announcements}, nil, nil); err != nil {
		t.Fatal(err.String())
	}
}

func assertRefusedCoordinationAnnouncements[T any](t *testing.T, remote *spine.DeviceRemote, wire *coordinationWire, client *model.FeatureAddressType,
	server spineapi.FeatureLocalInterface, command model.CmdType, actor, wrongActor model.UseCaseActorType, scenario model.UseCaseScenarioSupportType, calls <-chan T,
) {
	t.Helper()
	if code := replayCoordinationWrite(t, remote, wire, client, server, 20, command); code != model.ErrorNumberTypeCommandRejected || len(calls) != 0 {
		t.Fatalf("unannounced writer reached owner or returned %d", code)
	}
	for i, test := range []struct {
		name   string
		change func(*model.UseCaseInformationDataType)
	}{
		{"actor", func(a *model.UseCaseInformationDataType) { a.Actor = &wrongActor }},
		{"device", func(a *model.UseCaseInformationDataType) {
			a.Address.Device = ptr(model.AddressDeviceType("other-peer"))
		}},
		{"entity", func(a *model.UseCaseInformationDataType) { a.Address.Entity = []model.AddressEntityType{2} }},
		{"feature", func(a *model.UseCaseInformationDataType) { a.Address.Feature = ptr(model.AddressFeatureType(2)) }},
		{"use case", func(a *model.UseCaseInformationDataType) { a.UseCaseSupport[0].UseCaseName = ptr(opev) }},
		{"version", func(a *model.UseCaseInformationDataType) {
			a.UseCaseSupport[0].UseCaseVersion = ptr(model.SpecificationVersionType("1.0.0"))
		}},
		{"availability", func(a *model.UseCaseInformationDataType) { a.UseCaseSupport[0].UseCaseAvailable = ptr(false) }},
		{"scenario", func(a *model.UseCaseInformationDataType) {
			a.UseCaseSupport[0].ScenarioSupport = []model.UseCaseScenarioSupportType{4}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			address := *client
			announcement := coordinationAnnouncement(&address, actor, scenario)
			test.change(&announcement)
			announceCoordinationPeer(t, remote, announcement)
			if code := replayCoordinationWrite(t, remote, wire, client, server, model.MsgCounterType(21+i), command); code != model.ErrorNumberTypeCommandRejected || len(calls) != 0 {
				t.Fatalf("mismatched announcement reached owner or returned %d", code)
			}
		})
	}
	announceCoordinationPeer(t, remote, coordinationAnnouncement(client, actor, scenario),
		coordinationAnnouncement(client, model.UseCaseActorTypeCEM, scenario))
	if code := replayCoordinationWrite(t, remote, wire, client, server, 29, command); code != model.ErrorNumberTypeCommandRejected || len(calls) != 0 {
		t.Fatalf("conflicting roles reached owner or returned %d", code)
	}
	t.Run("different connection with the same address", func(t *testing.T) {
		other := spine.NewDeviceRemote(server.Device(), remote.Ski(), wire)
		other.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
			DeviceAddress: &model.DeviceAddressType{Device: client.Device},
		})
		entity := spine.NewEntityRemote(other, model.EntityTypeTypeCEM, client.Entity)
		entity.AddFeature(spine.NewFeatureRemote(uint(*client.Feature), entity, server.Type(), model.RoleTypeClient))
		other.AddEntity(entity)
		announceCoordinationPeer(t, other, coordinationAnnouncement(client, actor, scenario))
		if code := replayCoordinationWrite(t, other, wire, client, server, 30, command); code != model.ErrorNumberTypeCommandRejected || len(calls) != 0 {
			t.Fatalf("connection without the binding reached owner or returned %d", code)
		}
	})
}

func replayCoordinationWrite(t *testing.T, remote *spine.DeviceRemote, wire *coordinationWire, client *model.FeatureAddressType, feature spineapi.FeatureLocalInterface, counter model.MsgCounterType, command model.CmdType) model.ErrorNumberType {
	t.Helper()
	request := model.Datagram{Datagram: model.DatagramType{
		Header: model.HeaderType{AddressSource: client, AddressDestination: feature.Address(), MsgCounter: &counter,
			CmdClassifier: ptr(model.CmdClassifierTypeWrite), AckRequest: ptr(true)},
		Payload: model.PayloadType{Cmd: []model.CmdType{command}},
	}}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.HandleSpineMesssage(data); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		select {
		case result := <-wire.results:
			if result.counter == counter {
				return result.code
			}
		case <-ctx.Done():
			t.Fatal("no addressed SPINE result")
		}
	}
}

func TestAddressedCurveGroupAndScopedDelete(t *testing.T) {
	_, entity := preparedVehicle(t)
	kind := model.FeatureTypeTypeTimeSeries
	function := model.FunctionTypeTimeSeriesListData
	const seriesID model.TimeSeriesIdType = 2
	feature := &seriesFeature{
		FeatureLocalInterface: spine.NewFeatureLocal(entity.NextFeatureId(), entity, kind, model.RoleTypeServer),
		entity:                entity,
		curves:                map[model.TimeSeriesIdType]bool{seriesID: true},
	}
	feature.AddFunctionType(function, true, true)
	if err := feature.AddWriteApprovalCallback(feature.onWrite); err != nil {
		t.Fatal(err)
	}
	entity.AddFeature(feature)
	committed := &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{{
		TimeSeriesId: ptr(seriesID),
		TimeSeriesSlot: []model.TimeSeriesSlotType{{
			TimeSeriesSlotId: ptr(model.TimeSeriesSlotIdType(1)), Duration: model.NewDurationType(time.Minute), MaxValue: scaledNumber(31, 2),
		}},
	}}}
	if err := writeData(feature, function, committed); err != nil {
		t.Fatal(err)
	}
	wire := &coordinationWire{results: make(chan coordinationResult, 8)}
	client, remote := bindCoordinationReplay(t, entity, feature, kind, wire)
	calls := make(chan map[semreg.DefinitionID]semreg.Value, 3)
	feature.target.Write = func(_ context.Context, definition semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		fields := make(map[semreg.DefinitionID]semreg.Value, len(args))
		if definition.ID == "evse.operation."+curveOperation && !budget.Absolute.IsZero() && actor == "EnergyGuard" && scenario == "CEVC-sc2" {
			for _, field := range args {
				fields[field.ID] = field.Value
			}
		}
		calls <- fields
		if err := coordinationtest.ValidateVehicleEffects(definition, args); err != nil {
			return operations.Outcome{}, err
		}
		return operations.Outcome{Reply: operations.ReplyACK}, nil
	}
	relative := model.NewAbsoluteOrRelativeTimeTypeFromDuration
	series := model.TimeSeriesDataType{
		TimeSeriesId: ptr(seriesID), TimePeriod: &model.TimePeriodType{StartTime: relative(0), EndTime: relative(2 * time.Minute)},
		TimeSeriesSlot: []model.TimeSeriesSlotType{
			{TimeSeriesSlotId: ptr(model.TimeSeriesSlotIdType(0)), TimePeriod: &model.TimePeriodType{StartTime: relative(0)}, MaxValue: scaledNumber(31, 2)},
			{TimeSeriesSlotId: ptr(model.TimeSeriesSlotIdType(1)), TimePeriod: &model.TimePeriodType{StartTime: relative(time.Minute), EndTime: relative(2 * time.Minute)}, MaxValue: scaledNumber(32, 2)},
		},
	}
	command := model.CmdType{TimeSeriesListData: &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{series}}}
	assertRefusedCoordinationAnnouncements(t, remote, wire, client, feature, command, model.UseCaseActorTypeEnergyGuard, model.UseCaseActorTypeEnergyBroker, 2, calls)
	address := *client
	address.Feature = nil
	announceCoordinationPeer(t, remote, coordinationAnnouncement(&address, model.UseCaseActorTypeEnergyGuard, 2))
	clientEntity := remote.Entity(client.Entity)
	clientEntity.RemoveAllFeatures()
	clientEntity.AddFeature(spine.NewFeatureRemote(uint(*client.Feature), clientEntity, kind, model.RoleTypeClient))
	if code := replayCoordinationWrite(t, remote, wire, client, feature, 1, command); code != model.ErrorNumberTypeNoError {
		t.Fatalf("group curve wire result = %d", code)
	}
	call := receiveCoordinationCall(t, calls)
	if group := call["evse.coordination.curve.records"].Records; group == nil || len(*group) != 3 {
		t.Fatalf("group curve reached owner with %+v", call)
	}
	command.TimeSeriesListData.TimeSeriesData[0].TimeSeriesSlot = []model.TimeSeriesSlotType{{
		TimeSeriesSlotId: ptr(model.TimeSeriesSlotIdType(0)), TimePeriod: &model.TimePeriodType{StartTime: relative(0), EndTime: relative(2 * time.Minute)}, MaxValue: scaledNumber(31, 2),
	}}
	if code := replayCoordinationWrite(t, remote, wire, client, feature, 2, command); code != model.ErrorNumberTypeCommandRejected || len(calls) != 0 {
		t.Fatalf("unfiltered omission reached owner or returned %d", code)
	}
	command.Filter = []model.FilterType{*model.NewFilterTypePartial()}
	if code := replayCoordinationWrite(t, remote, wire, client, feature, 3, command); code != model.ErrorNumberTypeCommandRejected || len(calls) != 0 {
		t.Fatalf("partial period omission reached owner or returned %d", code)
	}
	command.Filter = nil
	command.TimeSeriesListData.TimeSeriesData[0].TimeSeriesSlot = series.TimeSeriesSlot
	for index, period := range []*model.TimePeriodType{nil, {EndTime: relative(2 * time.Minute)}} {
		command.TimeSeriesListData.TimeSeriesData[0].TimePeriod = period
		counter := model.MsgCounterType(4 + index)
		if code := replayCoordinationWrite(t, remote, wire, client, feature, counter, command); code != model.ErrorNumberTypeCommandRejected || len(calls) != 0 {
			t.Fatalf("malformed period reached owner or returned %d", code)
		}
	}
	command = model.CmdType{
		TimeSeriesListData: &model.TimeSeriesListDataType{},
		Filter: []model.FilterType{{
			CmdControl:                  &model.CmdControlType{Delete: &model.ElementTagType{}},
			TimeSeriesListDataSelectors: &model.TimeSeriesListDataSelectorsType{TimeSeriesId: ptr(seriesID), TimeSeriesSlotId: ptr(model.TimeSeriesSlotIdType(1))},
		}},
	}
	if code := replayCoordinationWrite(t, remote, wire, client, feature, 6, command); code != model.ErrorNumberTypeNoError {
		t.Fatalf("scoped curve delete wire result = %d", code)
	}
	call = receiveCoordinationCall(t, calls)
	if present, id := call["evse.coordination.curve.slots_present"].Boolean, call["evse.coordination.key.series_slot"].Quantity; present == nil || *present || id == nil || id.Number.Coefficient != "1" {
		t.Fatalf("scoped delete reached owner with %+v", call)
	}

	verifyCompoundCurveReplay(t, series, command.Filter[0], calls, func(counter model.MsgCounterType, command model.CmdType) model.ErrorNumberType {
		return replayCoordinationWrite(t, remote, wire, client, feature, counter, command)
	})
}

func verifyCompoundCurveReplay(t *testing.T, series model.TimeSeriesDataType, removal model.FilterType,
	calls <-chan map[semreg.DefinitionID]semreg.Value, replay func(model.MsgCounterType, model.CmdType) model.ErrorNumberType,
) {
	t.Helper()
	relative := model.NewAbsoluteOrRelativeTimeTypeFromDuration
	compound := model.CmdType{
		TimeSeriesListData: &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{series}},
		Filter:             []model.FilterType{removal, *model.NewFilterTypePartial()},
	}
	if code := replay(7, compound); code != model.ErrorNumberTypeNoError {
		t.Fatalf("delete and recreate wire result = %d", code)
	}
	call := receiveCoordinationCall(t, calls)
	removed := call["evse.coordination.curve.removed_slots"].Records
	if removed == nil || len(*removed) != 1 || len((*removed)[0]) != 1 ||
		(*removed)[0][0].ID != "evse.coordination.key.series_slot" || (*removed)[0][0].Value.Quantity.Number.Coefficient != "1" {
		t.Fatalf("compound removal selection %+v", call)
	}
	compound.TimeSeriesListData.TimeSeriesData[0].TimeSeriesSlot = []model.TimeSeriesSlotType{{
		TimeSeriesSlotId: ptr(model.TimeSeriesSlotIdType(0)), TimePeriod: &model.TimePeriodType{StartTime: relative(0), EndTime: relative(2 * time.Minute)}, MaxValue: scaledNumber(31, 2),
	}}
	if code := replay(8, compound); code != model.ErrorNumberTypeNoError {
		t.Fatalf("remove old slot and add another wire result = %d", code)
	}
	call = receiveCoordinationCall(t, calls)
	if group := call["evse.coordination.curve.records"].Records; group == nil || len(*group) != 2 {
		t.Fatalf("compound patch selection %+v", call)
	}
	selector := compound.Filter[0].TimeSeriesListDataSelectors
	for index, denied := range []struct {
		series, slot uint
		reversed     bool
	}{
		{3, 1, false},
		{2, 9, false},
		{2, 1, true},
	} {
		selector.TimeSeriesId, selector.TimeSeriesSlotId = ptr(model.TimeSeriesIdType(denied.series)), ptr(model.TimeSeriesSlotIdType(denied.slot))
		filters := append([]model.FilterType(nil), compound.Filter...)
		if denied.reversed {
			compound.Filter[0], compound.Filter[1] = compound.Filter[1], compound.Filter[0]
		}
		if code := replay(model.MsgCounterType(9+index), compound); code != model.ErrorNumberTypeCommandRejected || len(calls) != 0 {
			t.Fatalf("invalid compound write reached owner or returned %d for %+v", code, denied)
		}
		compound.Filter = filters
	}
}

func receiveCoordinationCall(t *testing.T, calls <-chan map[semreg.DefinitionID]semreg.Value) map[semreg.DefinitionID]semreg.Value {
	t.Helper()
	select {
	case call := <-calls:
		return call
	default:
		t.Fatal("wire acknowledged without an owner call")
		return nil
	}
}
