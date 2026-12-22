//go:build !eebusreg_second_host

package eebusservicebridge_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

type publishedHeatingPeer struct {
	*replayPeer
	features map[string]spineapi.FeatureLocalInterface
}

func (peer *publishedHeatingPeer) serve(entity spineapi.EntityLocalInterface, featureType model.FeatureTypeType, data map[model.FunctionType]any) {
	feature := entity.GetOrAddFeature(featureType, model.RoleTypeServer)
	for function, value := range data {
		feature.AddFunctionType(function, true, false)
		feature.SetData(function, value)
	}
	peer.features[strconv.FormatUint(uint64(entity.Address().Entity[0]), 10)+"/"+string(featureType)] = feature
}

func heatingScaled(number, scale int64) *model.ScaledNumberType {
	return &model.ScaledNumberType{Number: util.Ptr(model.NumberType(number)), Scale: util.Ptr(model.ScaleType(scale))}
}

func heatingMeasurement(commodity model.CommodityTypeType, scope model.ScopeTypeType, number int64) map[model.FunctionType]any {
	id := model.MeasurementIdType(0)
	return map[model.FunctionType]any{
		model.FunctionTypeMeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{
			MeasurementDescriptionData: []model.MeasurementDescriptionDataType{{
				MeasurementId: &id, CommodityType: util.Ptr(commodity), ScopeType: util.Ptr(scope),
				MeasurementType: util.Ptr(model.MeasurementTypeTypeTemperature), Unit: util.Ptr(model.UnitOfMeasurementTypedegC),
			}},
		},
		model.FunctionTypeMeasurementListData: &model.MeasurementListDataType{
			MeasurementData: []model.MeasurementDataType{{MeasurementId: &id, Value: heatingScaled(number, -1)}},
		},
	}
}

func heatingSetpoint(scope model.ScopeTypeType, number int64) map[model.FunctionType]any {
	id := model.SetpointIdType(1)
	return map[model.FunctionType]any{
		model.FunctionTypeSetpointDescriptionListData: &model.SetpointDescriptionListDataType{
			SetpointDescriptionData: []model.SetpointDescriptionDataType{{
				SetpointId: &id, ScopeType: util.Ptr(scope), Unit: util.Ptr(model.UnitOfMeasurementTypedegC),
				SetpointType: util.Ptr(model.SetpointTypeTypeValueAbsolute),
			}},
		},
		model.FunctionTypeSetpointListData: &model.SetpointListDataType{
			SetpointData: []model.SetpointDataType{{SetpointId: &id, Value: heatingScaled(number, -1)}},
		},
	}
}

func heatingSystemFunction(
	functionType model.HvacSystemFunctionTypeType, mode model.HvacOperationModeIdType, changeable bool, overrun *bool,
) map[model.FunctionType]any {
	id := model.HvacSystemFunctionIdType(0)
	modes := []model.HvacOperationModeTypeType{
		model.HvacOperationModeTypeTypeAuto, model.HvacOperationModeTypeTypeOn, model.HvacOperationModeTypeTypeOff,
	}
	descriptions := &model.HvacOperationModeDescriptionListDataType{}
	var ids []model.HvacOperationModeIdType
	for index, modeType := range modes {
		modeID := model.HvacOperationModeIdType(index)
		ids = append(ids, modeID)
		descriptions.HvacOperationModeDescriptionData = append(descriptions.HvacOperationModeDescriptionData,
			model.HvacOperationModeDescriptionDataType{OperationModeId: &modeID, OperationModeType: util.Ptr(modeType)})
	}
	data := map[model.FunctionType]any{
		model.FunctionTypeHvacSystemFunctionDescriptionListData: &model.HvacSystemFunctionDescriptionListDataType{
			HvacSystemFunctionDescriptionData: []model.HvacSystemFunctionDescriptionDataType{{
				SystemFunctionId: &id, SystemFunctionType: util.Ptr(functionType),
			}},
		},
		model.FunctionTypeHvacOperationModeDescriptionListData: descriptions,
		model.FunctionTypeHvacSystemFunctionOperationModeRelationListData: &model.HvacSystemFunctionOperationModeRelationListDataType{
			HvacSystemFunctionOperationModeRelationData: []model.HvacSystemFunctionOperationModeRelationDataType{{
				SystemFunctionId: &id, OperationModeId: ids,
			}},
		},
		model.FunctionTypeHvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{
			HvacSystemFunctionData: []model.HvacSystemFunctionDataType{{
				SystemFunctionId: &id, CurrentOperationModeId: &mode, IsOperationModeIdChangeable: &changeable, IsOverrunActive: overrun,
			}},
		},
	}
	if overrun != nil {
		data[model.FunctionTypeHvacOverrunDescriptionListData] = &model.HvacOverrunDescriptionListDataType{
			HvacOverrunDescriptionData: []model.HvacOverrunDescriptionDataType{{
				OverrunId: util.Ptr(model.HvacOverrunIdType(0)), OverrunType: util.Ptr(model.HvacOverrunTypeTypeOneTimeDhw),
				AffectedSystemFunctionId: []model.HvacSystemFunctionIdType{id},
			}},
		}
	}
	return data
}

func startPublishedHeatingPeer(t *testing.T, network replayNetwork) *publishedHeatingPeer {
	t.Helper()
	peer := &publishedHeatingPeer{
		replayPeer: startReplayPeer(t, twoHostRecording{}, network, "heating", false, false),
		features:   map[string]spineapi.FeatureLocalInterface{},
	}
	information := peer.local.EntityForType(model.EntityTypeTypeDeviceInformation).
		FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceClassification, model.RoleTypeServer)
	information.SetData(model.FunctionTypeDeviceClassificationManufacturerData, &model.DeviceClassificationManufacturerDataType{
		BrandName:  util.Ptr(model.DeviceClassificationStringType("SyntheticBrand")),
		VendorName: util.Ptr(model.DeviceClassificationStringType("SyntheticVendor")),
	})
	return peer
}

func (peer *publishedHeatingPeer) populate(t *testing.T, ctx context.Context, connection replayConnection, zones, rooms []uint) {
	t.Helper()
	_, host := connection.sender(t, ctx)
	source := peer.local.NodeManagement().Address()
	requireReplayACK(t, connection.ask(t, ctx, model.CmdClassifierTypeCall, source, host, model.CmdType{
		NodeManagementSubscriptionRequestCall: spine.NewNodeManagementSubscriptionRequestCallType(
			source, host, model.FeatureTypeTypeNodeManagement),
	}))
	var entities []spineapi.EntityLocalInterface
	add := func(entityType model.EntityTypeType, address uint) spineapi.EntityLocalInterface {
		entity := spine.NewEntityLocal(peer.local, entityType, []model.AddressEntityType{model.AddressEntityType(address)}, 0)
		entities = append(entities, entity)
		return entity
	}
	circuit := add(model.EntityTypeTypeDHWCircuit, 1)
	peer.serve(circuit, model.FeatureTypeTypeMeasurement,
		heatingMeasurement(model.CommodityTypeTypeDomestichotwater, model.ScopeTypeTypeDhwTemperature, 485))
	peer.serve(circuit, model.FeatureTypeTypeSetpoint, heatingSetpoint(model.ScopeTypeTypeDhwTemperature, 500))
	peer.serve(circuit, model.FeatureTypeTypeHvac, heatingSystemFunction(model.HvacSystemFunctionTypeTypeDhw, 1, true, util.Ptr(true)))
	for index, address := range zones {
		label := model.LabelType("synthetic household label " + strconv.Itoa(index+1))
		peer.serve(add(model.EntityTypeTypeHeatingZone, address), model.FeatureTypeTypeDeviceClassification, map[model.FunctionType]any{
			model.FunctionTypeDeviceClassificationUserData: &model.DeviceClassificationUserDataType{UserLabel: &label},
		})
	}
	for index, address := range rooms {
		number := int64(index + 1)
		room := add(model.EntityTypeTypeHvacRoom, address)
		peer.serve(room, model.FeatureTypeTypeMeasurement,
			heatingMeasurement(model.CommodityTypeTypeAir, model.ScopeTypeTypeRoomAirTemperature, 200+number))
		peer.serve(room, model.FeatureTypeTypeSetpoint, heatingSetpoint(model.ScopeTypeTypeRoomAirTemperature, 210+number))
		peer.serve(room, model.FeatureTypeTypeHvac,
			heatingSystemFunction(model.HvacSystemFunctionTypeTypeHeating, model.HvacOperationModeIdType(index%3), index != 1, nil))
	}
	peer.serve(add(model.EntityTypeTypeTemperatureSensor, 8), model.FeatureTypeTypeMeasurement,
		heatingMeasurement(model.CommodityTypeTypeAir, model.ScopeTypeTypeOutsideAirTemperature, 75))
	for _, entity := range entities {
		peer.local.AddEntity(entity)
	}
}

var heatingMembers = []string{"gateway_brand", "gateway_vendor", "mode_changeable", "zone_name"}

func readPublishedHeating(t *testing.T, ctx context.Context, site *host.Site) map[string]string {
	t.Helper()
	graph, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	published := map[string]string{}
	entities := map[string]string{}
	for _, snapshot := range graph.Snapshots {
		for _, resource := range snapshot.Resources {
			if slot := resource.Anchor.Slot; slot != nil && strings.HasPrefix(*slot, "device/d:_n:heating") {
				_, entity, _ := strings.Cut(*slot, "/entity/")
				entities[string(resource.ResourceID)] = entity
			}
		}
	}
	for _, snapshot := range graph.Snapshots {
		for _, envelope := range snapshot.Facts {
			fact, thermal := strings.CutPrefix(string(envelope.Key.FactID), "thermal.")
			if !thermal {
				continue
			}
			for _, candidate := range envelope.Candidates {
				entity, known := entities[*envelope.Key.Dimensions[0].Value.Text]
				if !known || candidate.Value == nil {
					t.Fatalf("heating fact without a device resource or value: %+v", candidate)
				}
				value := ""
				switch {
				case candidate.Value.Quantity != nil:
					value = string(candidate.Value.Quantity.Number.Coefficient) + "e" +
						strconv.Itoa(int(candidate.Value.Quantity.Number.Exponent10)) + " " + string(candidate.Value.Quantity.Unit)
				case candidate.Value.Symbol != nil:
					value = candidate.Value.Symbol.Token
				case candidate.Value.Boolean != nil:
					value = strconv.FormatBool(*candidate.Value.Boolean)
				}
				if candidate.Quality.Availability != semreg.AvailabilityAvailable || candidate.Quality.Freshness != semreg.FreshnessFresh {
					value += " " + string(candidate.Quality.Availability) + " " + string(candidate.Quality.Freshness)
				}
				published[entity+" "+fact] = value
			}
		}
	}
	cut, err := site.Cut(ctx)
	requireReplay(t, err)
	defer func() { requireReplay(t, cut.Close()) }()
	_, err = cut.Walk(ctx, host.WalkFilter{PageSize: 100}, func(entry host.WalkEntry) error {
		descriptor := entry.Descriptor
		if descriptor.Kind != tree.EntryAttribute || !slices.Contains(heatingMembers, descriptor.Local) {
			return nil
		}
		_, node, found := strings.Cut(string(descriptor.Ref), "/transports/")
		if !found {
			return fmt.Errorf("member %s is not on a node", descriptor.Ref)
		}
		node, _, _ = strings.Cut(node, "/")
		slot, err := base64.RawURLEncoding.DecodeString(node)
		if err != nil {
			return err
		}
		_, path, found := strings.Cut(string(slot), "device/d:_n:heating")
		if !found {
			return nil
		}
		if entry.Value != nil && entry.Value.Status != tree.StatusUnavailable && len(entry.Value.Encoded) != 0 {
			published[strings.TrimPrefix(path, "/entity/")+" "+descriptor.Local] = string(entry.Value.Encoded)
		}
		return nil
	})
	requireReplay(t, err)
	return published
}

func requirePublishedHeating(t *testing.T, ctx context.Context, site *host.Site, label string, want map[string]string) {
	t.Helper()
	awaitPublishedHeating(t, ctx, site, label, want, func(got map[string]string) bool { return maps.Equal(got, want) })
}

func awaitPublishedHeating(t *testing.T, ctx context.Context, site *host.Site, label string,
	want map[string]string, ready func(map[string]string) bool) {
	t.Helper()
	for {
		got := readPublishedHeating(t, ctx, site)
		if ready(got) {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("%s: published heating values\n got %q\nwant %q", label, got, want)
		}
		time.Sleep(time.Second)
	}
}

func observedHeating() map[string]string {
	want := map[string]string{
		" gateway_brand": "SyntheticBrand", " gateway_vendor": "SyntheticVendor",
		"1 measurement.dhw_temperature": "32165e-2 unit.kelvin", "1 setpoint.dhw_temperature_setpoint": "32315e-2 unit.kelvin",
		"1 mode.dhw": "on", "1 mode_changeable": "true", " overrun.one_time_dhw": "active",
		" measurement.outdoor_air_temperature": "28065e-2 unit.kelvin",
	}
	for _, zone := range []struct {
		entity, room, name, temperature, setpoint, mode, changeable string
	}{
		{"2", "5", "Zone 1", "29325e-2", "29425e-2", "auto", "true"},
		{"3", "6", "Zone 2", "29335e-2", "29435e-2", "on", "false"},
		{"12", "13", "Zone 3", "29345e-2", "29445e-2", "off", "true"},
	} {
		want[zone.entity+" zone_name"] = zone.name
		want[zone.entity+" mode_changeable"] = zone.changeable
		want[zone.entity+" mode.zone"] = zone.mode
		want[zone.entity+" measurement.air_temperature"] = zone.temperature + " unit.kelvin"
		want[zone.entity+" setpoint.temperature_setpoint"] = zone.setpoint + " unit.kelvin"
		want[zone.room+" mode_changeable"] = zone.changeable
		want[zone.room+" room.mode_zone"] = zone.mode
		want[zone.room+" room.measurement_air_temperature"] = zone.temperature + " unit.kelvin"
		want[zone.room+" room.setpoint_temperature_setpoint"] = zone.setpoint + " unit.kelvin"
	}
	return want
}

func TestRegisteredPeerPublishesHeatingValues(t *testing.T) {
	if secondHostRaceEnabled() {
		requireHeatingProofWithoutRace(t)
		return
	}
	network := replayNetworkForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	peer := startPublishedHeatingPeer(t, network)
	instance := replayInstance(t, filepath.Join(replayRoot(t), "node"), network, string(eebusdriver.PrimaryInstance), peer.replayPeer)
	factory := newReplayOwner(50)
	site := openReplayHost(t, ctx, factory, instance)
	connection := pairReplay(t, ctx, site, instance.Instance, peer.replayPeer, factory)
	peer.populate(t, ctx, connection, []uint{2, 3, 12}, []uint{5, 6, 13})
	requirePublishedHeating(t, ctx, site, "first observation", observedHeating())

	outdoor := peer.features["8/Measurement"]
	describe := func(scope model.ScopeTypeType) {
		data := heatingMeasurement(model.CommodityTypeTypeAir, scope, 75)
		outdoor.SetData(model.FunctionTypeMeasurementDescriptionListData, data[model.FunctionTypeMeasurementDescriptionListData])
	}
	drifted := observedHeating()
	delete(drifted, " measurement.outdoor_air_temperature")
	describe(model.ScopeTypeTypeRoomAirTemperature)
	requirePublishedHeating(t, ctx, site, "outdoor description drift", drifted)
	describe(model.ScopeTypeTypeOutsideAirTemperature)
	requirePublishedHeating(t, ctx, site, "outdoor description restored", observedHeating())

	peer.hub.SetAutoAccept(false)
	peer.hub.UnregisterRemoteSKI(connection.ski)
	connection.waitClosed(t, ctx)
	requirePublishedHeating(t, ctx, site, "disconnect", map[string]string{})

	changed := heatingMeasurement(model.CommodityTypeTypeDomestichotwater, model.ScopeTypeTypeDhwTemperature, 495)
	peer.features["1/Measurement"].SetData(model.FunctionTypeMeasurementListData, changed[model.FunctionTypeMeasurementListData])
	replaced := observedHeating()
	replaced["1 measurement.dhw_temperature"] = "32265e-2 unit.kelvin"
	peer.hub.SetAutoAccept(true)
	peer.hub.RegisterRemoteSKI(connection.ski)
	replayReconnect(t, ctx, site, instance.Instance, connection)
	awaitPublishedHeating(t, ctx, site, "replacement generation", replaced, func(got map[string]string) bool {
		for name, value := range got {
			if replaced[name] != value {
				t.Fatalf("replacement generation published %s = %q, want %q", name, value, replaced[name])
			}
		}
		return got["1 measurement.dhw_temperature"] == replaced["1 measurement.dhw_temperature"]
	})

	requireReplay(t, replayPairingCall(ctx, site, instance.Instance, "untrust", map[string]any{"ski": peer.ski}))
	requirePublishedHeating(t, ctx, site, "revoked trust", map[string]string{})
	time.Sleep(2 * time.Second)
	requirePublishedHeating(t, ctx, site, "revoked trust stays withdrawn", map[string]string{})
}

func requireHeatingProofWithoutRace(t *testing.T) {
	t.Helper()
	const proof = "TestRegisteredPeerPublishesHeatingValues"
	cmd := exec.Command("go", "test", "-race=false", "-count=1", "-timeout", "7m", "-v",
		"./internal/eebusservicebridge", "-run", "^"+proof+"$")
	cmd.Dir = moduleRoot(t)
	cmd.Env = withoutGowork(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+proof) {
		t.Fatalf("heating publication proof: %v\n%s", err, out)
	}
}
