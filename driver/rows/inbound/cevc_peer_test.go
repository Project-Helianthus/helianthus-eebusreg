package inbound

import (
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func boundCEVCPeer(t *testing.T, feature model.FeatureTypeType, seed map[model.FunctionType]any) (func(model.CmdType), func(model.FunctionType) any) {
	t.Helper()
	send, read := boundCommandPeer(t, "d:_n:synthetic-ev", feature, seed)
	return func(cmd model.CmdType) { send(cmd) }, read
}

func boundCommandPeer(t *testing.T, address string, feature model.FeatureTypeType, seed map[model.FunctionType]any) (func(model.CmdType) model.CmdType, func(model.FunctionType) any) {
	t.Helper()
	cem := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-cem", model.DeviceTypeTypeEnergyManagementSystem, "")
	ev := spine.NewDeviceLocal("", "", "", "", address, model.DeviceTypeTypeChargingStation, "")
	addr := []model.AddressEntityType{1}
	cemEntity := spine.NewEntityLocal(cem, model.EntityTypeTypeCEM, addr, 0)
	evEntity := spine.NewEntityLocal(ev, model.EntityTypeTypeEV, addr, 0)
	client := spine.NewFeatureLocal(1, cemEntity, feature, model.RoleTypeClient)
	server := spine.NewFeatureLocal(1, evEntity, feature, model.RoleTypeServer)
	circuitClient := spine.NewFeatureLocal(2, cemEntity, model.FeatureTypeTypeElectricalConnection, model.RoleTypeClient)
	circuit := spine.NewFeatureLocal(2, evEntity, model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	const parameters = model.FunctionTypeElectricalConnectionParameterDescriptionListData
	for function, data := range seed {
		destination := server
		if function == parameters {
			destination = circuit
		}
		destination.AddFunctionType(function, true, true)
		destination.SetData(function, data)
	}
	cemEntity.AddFeature(client)
	evEntity.AddFeature(server)
	if _, ok := seed[parameters]; ok {
		cemEntity.AddFeature(circuitClient)
		evEntity.AddFeature(circuit)
	}
	cem.AddEntity(cemEntity)
	ev.AddEntity(evEntity)

	toEV, toCEM := make(peerPayloads, 32), make(peerPayloads, 32)
	cemReceiver := cem.SetupRemoteDevice("synthetic-ev", toEV.writer(t))
	evReceiver := ev.SetupRemoteDevice("synthetic-cem", toCEM.writer(t))
	t.Cleanup(func() {
		cem.RemoveRemoteDevice("synthetic-ev")
		ev.RemoveRemoteDevice("synthetic-cem")
	})
	pump := func() []model.CmdType { return drainPeerPayloads(t, toEV, toCEM, evReceiver, cemReceiver) }
	pump()
	remote := cem.RemoteDeviceForSki("synthetic-ev").Entity(addr)
	target := remote.FeatureOfTypeAndRole(feature, model.RoleTypeServer)
	if !equalPointer(target.Address().Device, model.AddressDeviceType(address)) || !reflect.DeepEqual(target.Address().Entity, addr) {
		t.Fatalf("unexpected peer address: %+v", target.Address())
	}
	if _, err := client.BindToRemote(target.Address()); err != nil {
		t.Fatal(err)
	}
	pump()
	if got := ev.BindingManager().BindingsOnFeature(*server.Address()); len(got) != 1 {
		t.Fatalf("peer binding count = %d", len(got))
	}
	return func(cmd model.CmdType) model.CmdType {
			t.Helper()
			if _, err := remote.Device().Sender().Write(client.Address(), target.Address(), cmd); err != nil {
				t.Fatal(err)
			}
			writes := pump()
			if len(writes) != 1 || !reflect.DeepEqual(writes[0].Function, cmd.Function) {
				t.Fatalf("unexpected writes: %+v", writes)
			}
			return writes[0]
		}, func(function model.FunctionType) any {
			t.Helper()
			reader, source := client, target
			if function == parameters {
				reader = circuitClient
				source = remote.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
			}
			if _, err := reader.RequestRemoteData(function, nil, nil, source); err != nil {
				t.Fatal(err)
			}
			pump()
			return source.DataCopy(function)
		}
}

func TestSeriesSlotWritePreservesObservedFieldsAcrossPeer(t *testing.T) {
	const function = model.FunctionTypeTimeSeriesListData
	const series, other = model.TimeSeriesIdType(7), model.TimeSeriesIdType(8)
	const slot, sibling = model.TimeSeriesSlotIdType(3), model.TimeSeriesSlotIdType(4)
	target := model.TimeSeriesSlotType{
		TimeSeriesSlotId: pointer(slot), Duration: pointer(model.DurationType("PT5M")),
		MaxValue: model.NewScaledNumberType(1800), Value: model.NewScaledNumberType(1200),
	}
	kept := model.TimeSeriesSlotType{
		TimeSeriesSlotId: pointer(sibling), Duration: pointer(model.DurationType("PT20M")),
		MaxValue: model.NewScaledNumberType(2200),
	}
	initial := &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{
		{TimeSeriesId: pointer(series), TimeSeriesSlot: []model.TimeSeriesSlotType{target, kept}},
		{TimeSeriesId: pointer(other), TimeSeriesSlot: []model.TimeSeriesSlotType{target}},
	}}
	send, read := boundCEVCPeer(t, model.FeatureTypeTypeTimeSeries, map[model.FunctionType]any{function: initial})
	observed := read(function).(*model.TimeSeriesListDataType)
	want := target
	want.Duration = pointer(model.DurationType("PT15M"))
	want.MaxValue = model.NewScaledNumberType(3100)
	period := model.TimePeriodType{StartTime: pointer(model.AbsoluteOrRelativeTimeType("PT0S"))}
	write, ok := SeriesSlotWrite(*observed, series, slot, period, *want.Duration, *want.MaxValue)
	if !ok {
		t.Fatal("series write rejected by row")
	}
	if value, found := ReadSeriesSlot(*observed, series, slot); !found || !reflect.DeepEqual(value, target) {
		t.Fatal("building the write modified the observed slot")
	}
	send(write)
	got := read(function).(*model.TimeSeriesListDataType)
	if value, found := ReadSeriesSlot(*got, series, slot); !found || !reflect.DeepEqual(value, want) {
		t.Error("updated slot did not retain its forecast alongside the new duration and maximum")
	}
	if value, found := ReadSeriesSlot(*got, series, sibling); !found || !reflect.DeepEqual(value, kept) {
		t.Error("write changed or removed the sibling slot")
	}
	if value, found := ReadSeriesSlot(*got, other, slot); !found || !reflect.DeepEqual(value, target) {
		t.Error("write changed or removed the slot on the unrelated series")
	}
}

func TestSeriesSlotInverseAcrossPeer(t *testing.T) {
	const function = model.FunctionTypeTimeSeriesListData
	const series, other = model.TimeSeriesIdType(7), model.TimeSeriesIdType(8)
	const slot, sibling = model.TimeSeriesSlotIdType(3), model.TimeSeriesSlotIdType(4)
	kept := model.TimeSeriesSlotType{TimeSeriesSlotId: pointer(sibling), Duration: pointer(model.DurationType("PT5M")), MaxValue: model.NewScaledNumberType(1800)}
	removed := model.TimeSeriesSlotType{TimeSeriesSlotId: pointer(slot), Duration: pointer(model.DurationType("PT15M")), MaxValue: model.NewScaledNumberType(3100)}
	period := &model.TimePeriodType{StartTime: pointer(model.AbsoluteOrRelativeTimeType("PT0S"))}
	initial := &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{
		{TimeSeriesId: pointer(series), TimePeriod: period, TimeSeriesSlot: []model.TimeSeriesSlotType{removed, kept}},
		{TimeSeriesId: pointer(other), TimeSeriesSlot: []model.TimeSeriesSlotType{removed}},
	}}
	send, read := boundCEVCPeer(t, model.FeatureTypeTypeTimeSeries, map[model.FunctionType]any{function: initial})
	observed := read(function).(*model.TimeSeriesListDataType)
	inverse, ok := SeriesSlotInverse(*observed, series, slot)
	if !ok {
		t.Fatal("series inverse rejected by row")
	}
	send(inverse)
	got := read(function).(*model.TimeSeriesListDataType)
	if _, found := ReadSeriesSlot(*got, series, slot); found {
		t.Fatal("target slot survived inverse")
	}
	if value, found := ReadSeriesSlot(*got, series, sibling); !found || !reflect.DeepEqual(value, kept) {
		t.Fatalf("sibling slot changed: %+v, found %v", value, found)
	}
	if value, found := ReadSeriesSlot(*got, other, slot); !found || !reflect.DeepEqual(value, removed) {
		t.Fatalf("unrelated series changed: %+v, found %v", value, found)
	}
	inverse, ok = SeriesSlotInverse(*got, series, sibling)
	if !ok {
		t.Fatal("final slot inverse rejected by row")
	}
	send(inverse)
	got = read(function).(*model.TimeSeriesListDataType)
	for _, entry := range got.TimeSeriesData {
		if equalPointer(entry.TimeSeriesId, series) && len(entry.TimeSeriesSlot) == 0 && reflect.DeepEqual(entry.TimePeriod, period) {
			return
		}
	}
	t.Fatal("clearing the final slot did not preserve the series and its period")
}

func TestIncentiveTariffUpdatesAcrossPeer(t *testing.T) {
	const values = model.FunctionTypeIncentiveTableData
	const descriptions = model.FunctionTypeIncentiveTableDescriptionData
	const id, other = model.TariffIdType(7), model.TariffIdType(8)
	describe := func(id model.TariffIdType, name string) model.IncentiveTableDescriptionType {
		return model.IncentiveTableDescriptionType{TariffDescription: &model.TariffDescriptionDataType{
			TariffId: pointer(id), ScopeType: pointer(model.ScopeTypeTypeSimpleIncentiveTable), TariffWriteable: pointer(true),
			Description: pointer(model.DescriptionType(name)),
		}}
	}
	offer := func(id model.TariffIdType, value float64) model.IncentiveTableType {
		return model.IncentiveTableType{
			Tariff: &model.TariffDataType{TariffId: pointer(id)},
			IncentiveSlot: []model.IncentiveTableIncentiveSlotType{{Tier: []model.IncentiveTableTierType{{
				Incentive: []model.IncentiveDataType{{IncentiveId: pointer(model.IncentiveIdType(1)), Value: model.NewScaledNumberType(value)}},
			}}}},
		}
	}
	otherDescription, otherValue := describe(other, "sibling"), offer(other, 2)
	send, read := boundCEVCPeer(t, model.FeatureTypeTypeIncentiveTable, map[model.FunctionType]any{
		descriptions: &model.IncentiveTableDescriptionDataType{IncentiveTableDescription: []model.IncentiveTableDescriptionType{describe(id, "old"), otherDescription}},
		values:       &model.IncentiveTableDataType{IncentiveTable: []model.IncentiveTableType{offer(id, 1), otherValue}},
	})
	description, entry := describe(id, "new"), offer(id, 3)
	observedDescriptions := read(descriptions).(*model.IncentiveTableDescriptionDataType)
	observedValues := read(values).(*model.IncentiveTableDataType)
	write, ok := IncentiveTariffWrite(incentiveRow, *observedDescriptions, *observedValues, description, entry)
	if !ok {
		t.Fatal("tariff write rejected by row")
	}
	send(write[0])
	send(write[1])
	gotValues := read(values).(*model.IncentiveTableDataType)
	if got, found := ReadIncentiveTariff(*gotValues, id); !found || !reflect.DeepEqual(got, entry) {
		t.Errorf("written tariff = %+v, found %v", got, found)
	}
	gotDescriptions := read(descriptions).(*model.IncentiveTableDescriptionDataType)
	for _, want := range []model.IncentiveTableDescriptionType{description, otherDescription} {
		found := false
		for _, got := range gotDescriptions.IncentiveTableDescription {
			found = found || reflect.DeepEqual(got, want)
		}
		if !found {
			t.Errorf("missing description for tariff %d", *want.TariffDescription.TariffId)
		}
	}
	if got, found := ReadIncentiveTariff(*gotValues, other); !found || !reflect.DeepEqual(got, otherValue) {
		t.Errorf("sibling tariff after write = %+v, found %v", got, found)
	}
	send(IncentiveTariffInverse(*gotValues, id))
	gotValues = read(values).(*model.IncentiveTableDataType)
	if _, found := ReadIncentiveTariff(*gotValues, id); found {
		t.Error("target tariff survived inverse")
	}
	if got, found := ReadIncentiveTariff(*gotValues, other); !found || !reflect.DeepEqual(got, otherValue) {
		t.Errorf("sibling tariff after inverse = %+v, found %v", got, found)
	}
}
