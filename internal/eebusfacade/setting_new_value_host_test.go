package eebusfacade_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

type settingPeer struct {
	*identityPeer
	writes    atomic.Int64
	completed atomic.Int64
	refuse    atomic.Bool
}

// serve offers the functions of one server feature. A write of a listed
// function is counted and then accepted or refused by the peer.
func (peer *settingPeer) serve(
	t *testing.T, entity spineapi.EntityLocalInterface, featureType model.FeatureTypeType,
	data map[model.FunctionType]any, writable ...model.FunctionType,
) spineapi.FeatureLocalInterface {
	t.Helper()
	feature := entity.GetOrAddFeature(featureType, model.RoleTypeServer)
	for function, value := range data {
		write := false
		for _, candidate := range writable {
			write = write || candidate == function
		}
		feature.AddFunctionType(function, true, write)
		feature.SetData(function, value)
	}
	if len(writable) != 0 {
		requireIdentity(t, feature.AddWriteApprovalCallback(func(message *spineapi.Message) {
			peer.writes.Add(1)
			defer peer.completed.Add(1)
			answer := model.ErrorType{}
			if peer.refuse.Load() {
				answer.ErrorNumber = model.ErrorNumberTypeCommandRejected
			}
			feature.ApproveOrDenyWrite(message, answer)
			if message.Cmd.HvacOverrunListData != nil && answer.ErrorNumber == 0 {
				// The simulated circuit reports its one-time heating as running.
				state := feature.DataCopy(model.FunctionTypeHvacSystemFunctionListData).(*model.HvacSystemFunctionListDataType)
				active := message.Cmd.HvacOverrunListData.HvacOverrunData[0].OverrunStatus
				state.HvacSystemFunctionData[0].IsOverrunActive = util.Ptr(active != nil && *active == model.HvacOverrunStatusTypeActive)
				feature.SetData(model.FunctionTypeHvacSystemFunctionListData, state)
			}
		}))
	}
	return feature
}

func settingScaled(number, scale int64) *model.ScaledNumberType {
	return &model.ScaledNumberType{Number: util.Ptr(model.NumberType(number)), Scale: util.Ptr(model.ScaleType(scale))}
}

func settingSetpoint(scope model.ScopeTypeType, value, minimum, maximum int64, limits bool) map[model.FunctionType]any {
	id := model.SetpointIdType(1)
	data := map[model.FunctionType]any{
		model.FunctionTypeSetpointDescriptionListData: &model.SetpointDescriptionListDataType{
			SetpointDescriptionData: []model.SetpointDescriptionDataType{{
				SetpointId: &id, ScopeType: util.Ptr(scope), Unit: util.Ptr(model.UnitOfMeasurementTypedegC),
				SetpointType: util.Ptr(model.SetpointTypeTypeValueAbsolute),
			}},
		},
		model.FunctionTypeSetpointListData: &model.SetpointListDataType{
			SetpointData: []model.SetpointDataType{{SetpointId: &id, Value: settingScaled(value, -1), IsSetpointChangeable: util.Ptr(true)}},
		},
	}
	if limits {
		data[model.FunctionTypeSetpointConstraintsListData] = &model.SetpointConstraintsListDataType{
			SetpointConstraintsData: []model.SetpointConstraintsDataType{{
				SetpointId: &id, SetpointRangeMin: settingScaled(minimum, -1), SetpointRangeMax: settingScaled(maximum, -1),
				SetpointStepSize: settingScaled(5, -1),
			}},
		}
	}
	return data
}

// settingSystemFunction lists the modes auto, on and off. The function runs in auto.
func settingSystemFunction(functionType model.HvacSystemFunctionTypeType, overrun bool) map[model.FunctionType]any {
	id := model.HvacSystemFunctionIdType(0)
	descriptions := &model.HvacOperationModeDescriptionListDataType{}
	var modes []model.HvacOperationModeIdType
	for index, modeType := range []model.HvacOperationModeTypeType{
		model.HvacOperationModeTypeTypeAuto, model.HvacOperationModeTypeTypeOn, model.HvacOperationModeTypeTypeOff,
	} {
		mode := model.HvacOperationModeIdType(index)
		modes = append(modes, mode)
		descriptions.HvacOperationModeDescriptionData = append(descriptions.HvacOperationModeDescriptionData,
			model.HvacOperationModeDescriptionDataType{OperationModeId: &mode, OperationModeType: util.Ptr(modeType)})
	}
	state := model.HvacSystemFunctionDataType{
		SystemFunctionId: &id, CurrentOperationModeId: util.Ptr(model.HvacOperationModeIdType(0)), IsOperationModeIdChangeable: util.Ptr(true),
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
				SystemFunctionId: &id, OperationModeId: modes,
			}},
		},
	}
	if overrun {
		state.IsOverrunActive = util.Ptr(false)
		data[model.FunctionTypeHvacOverrunDescriptionListData] = &model.HvacOverrunDescriptionListDataType{
			HvacOverrunDescriptionData: []model.HvacOverrunDescriptionDataType{{
				OverrunId: util.Ptr(model.HvacOverrunIdType(0)), OverrunType: util.Ptr(model.HvacOverrunTypeTypeOneTimeDhw),
				AffectedSystemFunctionId: []model.HvacSystemFunctionIdType{id},
			}},
		}
		data[model.FunctionTypeHvacOverrunListData] = &model.HvacOverrunListDataType{
			HvacOverrunData: []model.HvacOverrunDataType{{
				OverrunId: util.Ptr(model.HvacOverrunIdType(0)), OverrunStatus: util.Ptr(model.HvacOverrunStatusTypeInactive),
				IsOverrunStatusChangeable: util.Ptr(true),
			}},
		}
	}
	data[model.FunctionTypeHvacSystemFunctionListData] = &model.HvacSystemFunctionListDataType{
		HvacSystemFunctionData: []model.HvacSystemFunctionDataType{state},
	}
	return data
}

type heatingFeatures struct {
	waterSetpoint, water, roomSetpoint, room spineapi.FeatureLocalInterface
}

func (peer *settingPeer) serveHeating(t *testing.T, limits bool) heatingFeatures {
	t.Helper()
	entity := func(kind model.EntityTypeType, address model.AddressEntityType) *spine.EntityLocal {
		added := spine.NewEntityLocal(peer.local, kind, []model.AddressEntityType{address}, 0)
		peer.local.AddEntity(added)
		return added
	}
	circuit := entity(model.EntityTypeTypeDHWCircuit, 4)
	zone := entity(model.EntityTypeTypeHeatingZone, 5)
	room := entity(model.EntityTypeTypeHvacRoom, 6)
	peer.serve(t, zone, model.FeatureTypeTypeDeviceClassification, map[model.FunctionType]any{
		model.FunctionTypeDeviceClassificationUserData: &model.DeviceClassificationUserDataType{
			UserLabel: util.Ptr(model.LabelType("Synthetic zone")),
		},
	})
	return heatingFeatures{
		waterSetpoint: peer.serve(t, circuit, model.FeatureTypeTypeSetpoint,
			settingSetpoint(model.ScopeTypeTypeDhwTemperature, 450, 350, 600, limits), model.FunctionTypeSetpointListData),
		water: peer.serve(t, circuit, model.FeatureTypeTypeHvac, settingSystemFunction(model.HvacSystemFunctionTypeTypeDhw, true),
			model.FunctionTypeHvacSystemFunctionListData, model.FunctionTypeHvacOverrunListData),
		roomSetpoint: peer.serve(t, room, model.FeatureTypeTypeSetpoint,
			settingSetpoint(model.ScopeTypeTypeRoomAirTemperature, 200, 50, 300, limits), model.FunctionTypeSetpointListData),
		room: peer.serve(t, room, model.FeatureTypeTypeHvac, settingSystemFunction(model.HvacSystemFunctionTypeTypeHeating, false),
			model.FunctionTypeHvacSystemFunctionListData),
	}
}

// serveCharger offers one phase of a connected vehicle with an allocated and a
// recommended current of 10 A, permitted from 6 A to 16 A.
func (peer *settingPeer) serveCharger(t *testing.T, limits bool) spineapi.FeatureLocalInterface {
	t.Helper()
	station := spine.NewEntityLocal(peer.local, model.EntityTypeTypeEVSE, []model.AddressEntityType{1}, 0)
	peer.local.AddEntity(station)
	vehicle := spine.NewEntityLocal(peer.local, model.EntityTypeTypeEV, []model.AddressEntityType{1, 1}, 0)
	measurement := model.MeasurementIdType(1)
	descriptions := &model.LoadControlLimitDescriptionListDataType{}
	values := &model.LoadControlLimitListDataType{}
	for index, entry := range []struct {
		category model.LoadControlCategoryType
		scope    model.ScopeTypeType
	}{
		{model.LoadControlCategoryTypeObligation, model.ScopeTypeTypeOverloadProtection},
		{model.LoadControlCategoryTypeRecommendation, model.ScopeTypeTypeSelfConsumption},
	} {
		id := model.LoadControlLimitIdType(index + 1)
		descriptions.LoadControlLimitDescriptionData = append(descriptions.LoadControlLimitDescriptionData, model.LoadControlLimitDescriptionDataType{
			LimitId: &id, MeasurementId: &measurement, LimitCategory: util.Ptr(entry.category), ScopeType: util.Ptr(entry.scope),
			LimitType: util.Ptr(model.LoadControlLimitTypeTypeMaxValueLimit), Unit: util.Ptr(model.UnitOfMeasurementTypeA),
		})
		values.LoadControlLimitData = append(values.LoadControlLimitData, model.LoadControlLimitDataType{
			LimitId: &id, IsLimitActive: util.Ptr(true), IsLimitChangeable: util.Ptr(true), Value: settingScaled(10, 0),
		})
	}
	loadControl := peer.serve(t, vehicle, model.FeatureTypeTypeLoadControl, map[model.FunctionType]any{
		model.FunctionTypeLoadControlLimitDescriptionListData: descriptions,
		model.FunctionTypeLoadControlLimitListData:            values,
	}, model.FunctionTypeLoadControlLimitListData)
	electrical := map[model.FunctionType]any{
		model.FunctionTypeElectricalConnectionParameterDescriptionListData: &model.ElectricalConnectionParameterDescriptionListDataType{
			ElectricalConnectionParameterDescriptionData: []model.ElectricalConnectionParameterDescriptionDataType{{
				ElectricalConnectionId: util.Ptr(model.ElectricalConnectionIdType(0)), ParameterId: util.Ptr(model.ElectricalConnectionParameterIdType(1)),
				MeasurementId: &measurement, AcMeasuredPhases: util.Ptr(model.ElectricalConnectionPhaseNameTypeA),
			}},
		},
	}
	if limits {
		electrical[model.FunctionTypeElectricalConnectionPermittedValueSetListData] = &model.ElectricalConnectionPermittedValueSetListDataType{
			ElectricalConnectionPermittedValueSetData: []model.ElectricalConnectionPermittedValueSetDataType{{
				ElectricalConnectionId: util.Ptr(model.ElectricalConnectionIdType(0)), ParameterId: util.Ptr(model.ElectricalConnectionParameterIdType(1)),
				PermittedValueSet: []model.ScaledNumberSetType{{Range: []model.ScaledNumberRangeType{{
					Min: settingScaled(6, 0), Max: settingScaled(16, 0),
				}}}},
			}},
		}
	}
	peer.serve(t, vehicle, model.FeatureTypeTypeElectricalConnection, electrical)
	peer.local.AddEntity(vehicle)
	for _, useCase := range []model.UseCaseNameType{
		model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment,
		model.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging,
	} {
		vehicle.AddUseCaseSupport(model.UseCaseActorTypeEV, useCase, "1.0.1", model.UseCaseDocumentSubRevisionRelease, true,
			[]model.UseCaseScenarioSupportType{1})
	}
	return loadControl
}

type settingHost struct {
	ctx    context.Context
	site   *host.Site
	peer   *settingPeer
	marker int64
}

func openSettingHost(t *testing.T, ctx context.Context, serve func(*settingPeer)) *settingHost {
	t.Helper()
	networkName, address := identityNetwork(t)
	peer := &settingPeer{identityPeer: startIdentityPeer(t, networkName, address)}
	serve(peer)
	root, err := os.MkdirTemp(os.TempDir(), "es-")
	requireIdentity(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	root, err = filepath.EvalSymlinks(root)
	requireIdentity(t, err)
	options, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: filepath.Join(root, "node"), Interface: networkName, ListenAddress: identityPort(t, address),
		DiscoveryEnabled: true, PairingPolicy: eebusruntime.PairingPolicyClosed,
		Remotes: []eebusruntime.Remote{{SKI: peer.ski}},
	})
	requireIdentity(t, err)
	site, _ := openIdentityHost(t, ctx, t.TempDir(), options, eebusdriver.NewFactory())
	pairIdentityPeer(t, ctx, site, peer.ski)
	// The first connection starts before trust is confirmed, so the simulated
	// device connects once more and discovers the host as a paired one.
	awaitPublishedIdentity(t, ctx, site, peer.identityPeer, "first publication", true)
	h := &settingHost{ctx: ctx, site: site, peer: peer, marker: 3500}
	h.connect(t, h.disconnect(t))
	return h
}

func (h *settingHost) disconnect(t *testing.T) *identityLink {
	t.Helper()
	return disconnectIdentityPeer(t, h.ctx, h.site, h.peer.identityPeer)
}

func (h *settingHost) connect(t *testing.T, previous *identityLink) *identityLink {
	t.Helper()
	link, _ := reconnectIdentityPeer(t, h.ctx, h.site, h.peer.identityPeer, previous)
	return link
}

func (h *settingHost) capture(t *testing.T) semdriver.SemanticCut {
	t.Helper()
	cut, err := h.site.Tree().SemanticInput(semdriver.Filter{}).Capture(h.ctx, semdriver.Filter{})
	requireIdentity(t, err)
	return cut
}

func availableSettingRouteOf(cut semdriver.SemanticCut, operationID string) (semdriver.SettingRoute, bool) {
	for _, route := range cut.SettingRoutes {
		if string(route.Operation.ID) == operationID &&
			settingCapabilityOf(cut, route.Route.CapabilityInstance).Availability == semreg.AvailabilityAvailable {
			return route, true
		}
	}
	return semdriver.SettingRoute{}, false
}

func (h *settingHost) awaitRoutes(t *testing.T, operations ...string) {
	t.Helper()
	deadline, cancel := context.WithTimeout(h.ctx, time.Minute)
	defer cancel()
	var missing []string
	for {
		cut := h.capture(t)
		missing = missing[:0]
		for _, id := range operations {
			if _, ok := availableSettingRouteOf(cut, id); !ok {
				missing = append(missing, id)
			}
		}
		if len(missing) == 0 {
			return
		}
		if deadline.Err() != nil {
			t.Fatalf("no setting route for %v", missing)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func settingCapabilityOf(cut semdriver.SemanticCut, id semreg.CapabilityInstanceID) semreg.CapabilityInstance {
	for _, snapshot := range cut.Snapshots {
		for _, capability := range snapshot.Capabilities {
			if capability.InstanceID == id {
				return capability
			}
		}
	}
	return semreg.CapabilityInstance{}
}

// invoke calls one setting through the host's public method tree. A call built
// on a cut that a publication has since overtaken is built again.
func (h *settingHost) invoke(t *testing.T, operationID string, arguments ...semreg.TypedField) semdriver.OperationResult {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		result := h.invokeOnce(t, operationID, arguments...)
		if result.Delivery != operation.DeliveryNotSent || !strings.HasSuffix(result.Reason, "admission:revision_conflict") || time.Now().After(deadline) {
			return result
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (h *settingHost) invokeOnce(t *testing.T, operationID string, arguments ...semreg.TypedField) semdriver.OperationResult {
	t.Helper()
	return h.dispatch(t, settingRequest(t, h.capture(t), operationID, arguments...))
}

func settingRequest(t *testing.T, captured semdriver.SemanticCut, operationID string, arguments ...semreg.TypedField) semdriver.OperationRequest {
	t.Helper()
	route, ok := availableSettingRouteOf(captured, operationID)
	if !ok {
		t.Fatalf("no setting route for %s", operationID)
	}
	var request *semdriver.OperationRequest
	for _, snapshot := range captured.Snapshots {
		for _, capability := range snapshot.Capabilities {
			if capability.InstanceID == route.Route.CapabilityInstance {
				request = &semdriver.OperationRequest{
					AssetID: snapshot.AssetID, BindingID: capability.BindingID, CapabilityInstanceID: capability.InstanceID,
					Operation: route.Operation, Arguments: arguments, ExpectedSemanticRevision: snapshot.Revisions.Semantic,
					ExpectedCapabilityRevision: snapshot.Revisions.Capabilities, ExpectedCapabilityInstanceRevision: capability.Revision,
					ExpectedDriverGeneration: capability.DriverGeneration, ExpectedSourceEpochID: capability.SourceEpochID,
					Preconditions: []operation.Precondition{}, Timeout: 15 * time.Second,
				}
			}
		}
	}
	if request == nil {
		t.Fatalf("no capability for %s", operationID)
	}
	return *request
}

// dispatch hands one request to the host's public method for its operation.
func (h *settingHost) dispatch(t *testing.T, request semdriver.OperationRequest) semdriver.OperationResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	segment, err := tree.DefinitionSegment(request.Operation)
	requireIdentity(t, err)
	cut, err := h.site.Cut(ctx)
	requireIdentity(t, err)
	defer func() { requireIdentity(t, cut.Close()) }()
	prepared, err := cut.Prepare(ctx, host.MethodSelection{
		Method: tree.MethodRef(tree.Key{
			Node: tree.NodePath{Installation: "installation.synthetic"}, Facet: tree.KeywordMethods, Domain: tree.KeywordSem,
			Segment: segment,
		}.String()),
		Input: tree.Input{Request: &request},
	})
	requireIdentity(t, err)
	receipt, err := h.site.Invoke(ctx, prepared)
	requireIdentity(t, err)
	outcome, err := h.site.WaitOutcome(ctx, receipt.ID)
	requireIdentity(t, err)
	if outcome.Operation == nil {
		t.Fatalf("%s: outcome %+v", request.Operation.ID, outcome)
	}
	return *outcome.Operation
}

// published waits until the fact carries the value the peer reads back.
func (h *settingHost) published(t *testing.T, factID string, want string) {
	t.Helper()
	deadline, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	awaitIdentity(t, deadline, factID+" published as "+want, func() bool {
		return hasPublishedSetting(h.capture(t), factID, want)
	})
}

func hasPublishedSetting(cut semdriver.SemanticCut, factID string, want string) bool {
	for _, snapshot := range cut.Snapshots {
		for _, envelope := range snapshot.Facts {
			if string(envelope.Key.FactID) != factID {
				continue
			}
			for _, candidate := range envelope.Candidates {
				if candidate.Value == nil || candidate.Quality.Availability != semreg.AvailabilityAvailable {
					continue
				}
				if quantity := candidate.Value.Quantity; quantity != nil {
					number := quantity.Number
					if number.Coefficient+"e"+strconv.Itoa(int(number.Exponent10)) == want {
						return true
					}
				}
				if symbol := candidate.Value.Symbol; symbol != nil && symbol.Token == want {
					return true
				}
			}
		}
	}
	return false
}

// presentPublished waits until a capability states the value the peer reads back
// as the present one.
func (h *settingHost) presentPublished(t *testing.T, factID string, want string) {
	t.Helper()
	deadline, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	var seen []string
	for {
		seen = seen[:0]
		for _, snapshot := range h.capture(t).Snapshots {
			for _, capability := range snapshot.Capabilities {
				for _, field := range capability.Constraints {
					if string(field.ID) == factID && field.Value.Quantity != nil && capability.Availability == semreg.AvailabilityAvailable {
						number := field.Value.Quantity.Number
						seen = append(seen, number.Coefficient+"e"+strconv.Itoa(int(number.Exponent10)))
					}
				}
			}
		}
		if len(seen) == 1 && seen[0] == want {
			return
		}
		if deadline.Err() != nil {
			t.Fatalf("%s present value = %v, want %s", factID, seen, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func settingQuantity(id, coefficient string, exponent int32, unit semreg.DefinitionID) semreg.TypedField {
	return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit,
	}}}
}

func settingSymbol(id, token string) semreg.TypedField {
	return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
		Namespace: semreg.DefinitionID(id), Token: token, Known: true,
	}}}
}

func settingPhase(operation, amperes string) []semreg.TypedField {
	active := true
	return []semreg.TypedField{
		settingQuantity(operation, amperes, 0, "unit.ampere"),
		{ID: semreg.DefinitionID(operation + "_active"), Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &active}},
	}
}

func (h *settingHost) accepted(t *testing.T, operationID string, arguments ...semreg.TypedField) {
	t.Helper()
	before := h.peer.writes.Load()
	result := h.invoke(t, operationID, arguments...)
	h.requireAccepted(t, operationID, before, result)
}

func (h *settingHost) requireAccepted(t *testing.T, operationID string, before int64, result semdriver.OperationResult) {
	t.Helper()
	if result.Status != "protocol_ack" || result.Delivery != operation.DeliverySent || result.Acknowledgement != operation.AckAccepted {
		t.Fatalf("%s = %+v, want an accepted write", operationID, result)
	}
	if after := h.peer.writes.Load(); after != before+1 {
		t.Fatalf("%s: native writes = %d, want 1", operationID, after-before)
	}
}

func (h *settingHost) notSent(t *testing.T, operationID, reason string, arguments ...semreg.TypedField) {
	t.Helper()
	before := h.peer.writes.Load()
	result := h.invoke(t, operationID, arguments...)
	if result.Delivery != operation.DeliveryNotSent || !strings.HasPrefix(result.Reason, reason) {
		t.Fatalf("%s = %+v, want not sent with reason %q", operationID, result, reason)
	}
	if after := h.peer.writes.Load(); after != before {
		t.Fatalf("%s: a refused request reached the peer", operationID)
	}
}

func (h *settingHost) refused(t *testing.T, operationID string, arguments ...semreg.TypedField) {
	t.Helper()
	before := h.peer.writes.Load()
	h.peer.refuse.Store(true)
	defer h.peer.refuse.Store(false)
	result := h.invoke(t, operationID, arguments...)
	if result.Status != "failed" || result.Delivery != operation.DeliverySent || result.Acknowledgement != operation.AckRejected {
		t.Fatalf("%s = %+v, want the device's refusal", operationID, result)
	}
	if after := h.peer.writes.Load(); after != before+1 {
		t.Fatalf("%s: native writes = %d, want 1", operationID, after-before)
	}
}

func setpointText(t *testing.T, feature spineapi.FeatureLocalInterface) float64 {
	t.Helper()
	return feature.DataCopy(model.FunctionTypeSetpointListData).(*model.SetpointListDataType).SetpointData[0].Value.GetValue()
}

func functionMode(feature spineapi.FeatureLocalInterface) model.HvacOperationModeIdType {
	return *feature.DataCopy(model.FunctionTypeHvacSystemFunctionListData).(*model.HvacSystemFunctionListDataType).
		HvacSystemFunctionData[0].CurrentOperationModeId
}

func overrunStatus(feature spineapi.FeatureLocalInterface) model.HvacOverrunStatusType {
	return *feature.DataCopy(model.FunctionTypeHvacOverrunListData).(*model.HvacOverrunListDataType).HvacOverrunData[0].OverrunStatus
}

func phaseCurrent(feature spineapi.FeatureLocalInterface, limit model.LoadControlLimitIdType) float64 {
	for _, row := range feature.DataCopy(model.FunctionTypeLoadControlLimitListData).(*model.LoadControlLimitListDataType).LoadControlLimitData {
		if *row.LimitId == limit {
			return row.Value.GetValue()
		}
	}
	return -1
}

const (
	setWaterTemperature = "thermal.operation.set_dhw_temperature"
	setWaterMode        = "thermal.operation.set_dhw_mode"
	setOneTimeWater     = "thermal.operation.set_overrun_one_time_dhw"
	setZoneTemperature  = "thermal.operation.set_temperature"
	setZoneMode         = "thermal.operation.set_zone_mode"
	setRoomMode         = "thermal.room.operation_set_zone_mode"
	setAllocated        = "evse.operation.set_allocated_current_phase"
	setRecommended      = "evse.operation.set_recommended_current_phase"
)

func settingLimitsText(t *testing.T, cut semdriver.SemanticCut, operationID string) string {
	t.Helper()
	route, ok := availableSettingRouteOf(cut, operationID)
	if !ok {
		t.Fatalf("no setting route for %s", operationID)
	}
	if route.Limits == nil {
		return "none"
	}
	out := string(route.Limits.Origin)
	for _, bound := range []*semreg.Quantity{route.Limits.Min, route.Limits.Max, route.Limits.Step} {
		if bound != nil {
			out += " " + bound.Number.Coefficient + "e" + strconv.Itoa(int(bound.Number.Exponent10)) + " " + string(bound.Unit)
		}
	}
	return out
}

func runSettingProof(t *testing.T, proof string) bool {
	t.Helper()
	if !identityProofRaceEnabled() {
		return true
	}
	command := exec.Command("go", "test", "-race=false", "-count=1", "-timeout", "8m", "-v", ".", "-run", "^"+proof+"$")
	command.Env = append(os.Environ(), "GOWORK=off")
	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: "+proof) {
		t.Fatalf("paired peer setting proof: %v\n%s", err, output)
	}
	return false
}

func TestPairedPeerReceivesNewHeatingSettings(t *testing.T) {
	if !runSettingProof(t, "TestPairedPeerReceivesNewHeatingSettings") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var features heatingFeatures
	h := openSettingHost(t, ctx, func(peer *settingPeer) { features = peer.serveHeating(t, true) })
	h.awaitRoutes(t, setWaterTemperature, setWaterMode, setOneTimeWater, setZoneTemperature, setZoneMode, setRoomMode)

	cut := h.capture(t)
	for id, want := range map[string]string{
		setWaterTemperature: "device_query 30815e-2 unit.kelvin 33315e-2 unit.kelvin 5e-1 unit.kelvin",
		setZoneTemperature:  "device_query 27815e-2 unit.kelvin 30315e-2 unit.kelvin 5e-1 unit.kelvin",
	} {
		if got := settingLimitsText(t, cut, id); got != want {
			t.Fatalf("%s limits = %s, want %s", id, got, want)
		}
	}

	// Each request differs from the present value and comes well after it was read.
	time.Sleep(2 * time.Second)
	water := "thermal.setpoint.dhw_temperature_setpoint"
	h.accepted(t, setWaterTemperature, settingQuantity(water, "32315", -2, "unit.kelvin"))
	h.published(t, water, "32315e-2")
	if got := setpointText(t, features.waterSetpoint); got != 50 {
		t.Fatalf("hot-water temperature at the peer = %v", got)
	}
	h.accepted(t, setWaterMode, settingSymbol("thermal.mode.dhw", "off"))
	h.published(t, "thermal.mode.dhw", "off")
	if got := functionMode(features.water); got != 2 {
		t.Fatalf("hot-water mode at the peer = %v", got)
	}
	h.accepted(t, setZoneMode, settingSymbol("thermal.mode.zone", "on"))
	h.published(t, "thermal.mode.zone", "on")
	if got := functionMode(features.room); got != 1 {
		t.Fatalf("zone mode at the peer = %v", got)
	}
	zone := "thermal.setpoint.temperature_setpoint"
	h.accepted(t, setZoneTemperature, settingQuantity(zone, "29465", -2, "unit.kelvin"))
	h.published(t, zone, "29465e-2")
	if got := setpointText(t, features.roomSetpoint); got != 21.5 {
		t.Fatalf("zone temperature at the peer = %v", got)
	}
	overrun := "thermal.overrun.one_time_dhw"
	h.accepted(t, setOneTimeWater, settingSymbol(overrun, "active"))
	h.published(t, overrun, "active")
	if got := overrunStatus(features.water); got != model.HvacOverrunStatusTypeActive {
		t.Fatalf("one-time hot water at the peer = %v", got)
	}

	const outside = "semantic.operation.reason.outside_limit "
	h.notSent(t, setWaterTemperature, outside+"max=33315e-2 unit.kelvin", settingQuantity(water, "33415", -2, "unit.kelvin"))
	h.notSent(t, setWaterTemperature, outside+"min=30815e-2 unit.kelvin", settingQuantity(water, "30715", -2, "unit.kelvin"))
	h.notSent(t, setZoneTemperature, outside+"max=30315e-2 unit.kelvin", settingQuantity(zone, "30415", -2, "unit.kelvin"))
	h.notSent(t, setZoneTemperature, outside+"min=27815e-2 unit.kelvin", settingQuantity(zone, "27715", -2, "unit.kelvin"))
	h.notSent(t, setZoneMode, "", settingSymbol("thermal.mode.zone", "eco"))
	h.notSent(t, setWaterMode, "", settingSymbol("thermal.mode.dhw", "eco"))
	h.notSent(t, setRoomMode, "", settingSymbol("thermal.room.mode_zone", "eco"))

	h.refused(t, setWaterTemperature, settingQuantity(water, "32815", -2, "unit.kelvin"))
	h.refused(t, setZoneMode, settingSymbol("thermal.mode.zone", "off"))
	if setpointText(t, features.waterSetpoint) != 50 || functionMode(features.room) != 1 {
		t.Fatal("a refused write changed the peer")
	}
}

func TestPairedPeerTemperatureSettingsSurviveReconnect(t *testing.T) {
	if !runSettingProof(t, "TestPairedPeerTemperatureSettingsSurviveReconnect") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var features heatingFeatures
	h := openSettingHost(t, ctx, func(peer *settingPeer) { features = peer.serveHeating(t, true) })
	const water = "thermal.setpoint.dhw_temperature_setpoint"
	const zone = "thermal.setpoint.temperature_setpoint"
	settings := []string{setWaterTemperature, setZoneTemperature, setWaterMode, setOneTimeWater, setZoneMode, setRoomMode}
	h.awaitRoutes(t, settings...)
	link := h.peer.currentLink()
	cut := h.readySettingCut(t, link)
	write := func(operationID string, feature spineapi.FeatureLocalInterface, functions []model.FunctionType, argument semreg.TypedField) {
		t.Helper()
		nextCut := h.watchReadback(t, link, feature, functions...)
		writes := h.peer.writes.Load()
		h.requireAccepted(t, operationID, writes, h.dispatch(t, settingRequest(t, cut, operationID, argument)))
		cut = nextCut()
	}
	setpoint := []model.FunctionType{model.FunctionTypeSetpointListData}
	write(setWaterTemperature, features.waterSetpoint, setpoint, settingQuantity(water, "32315", -2, "unit.kelvin"))
	requirePublishedSetting(t, cut, water, "32315e-2")
	write(setZoneTemperature, features.roomSetpoint, setpoint, settingQuantity(zone, "29465", -2, "unit.kelvin"))
	requirePublishedSetting(t, cut, zone, "29465e-2")

	before := cut
	old := map[string]semreg.CapabilityInstance{}
	for _, id := range settings {
		route, ok := availableSettingRouteOf(before, id)
		capability := settingCapabilityOf(before, route.Route.CapabilityInstance)
		if !ok {
			t.Fatalf("%s has no available capability before disconnect", id)
		}
		old[id] = capability
	}
	previous := h.disconnect(t)
	disconnected := h.capture(t)
	for id, capability := range old {
		if _, ok := availableSettingRouteOf(disconnected, id); ok ||
			settingCapabilityOf(disconnected, capability.InstanceID).Availability != semreg.AvailabilityWithdrawn {
			t.Fatalf("%s capability %s was not withdrawn on disconnect", id, capability.InstanceID)
		}
	}
	for _, snapshot := range disconnected.Snapshots {
		for _, fact := range snapshot.Facts {
			if fact.Key.FactID != water && fact.Key.FactID != zone {
				continue
			}
			for _, candidate := range fact.Candidates {
				if candidate.Quality.Availability == semreg.AvailabilityAvailable {
					t.Fatalf("%s still has an available observation after disconnect: %+v", fact.Key.FactID, candidate)
				}
			}
		}
	}
	link = h.connect(t, previous)
	h.awaitRoutes(t, settings...)
	cut = h.readySettingCut(t, link)
	reconnected := cut
	for id, previous := range old {
		route, ok := availableSettingRouteOf(reconnected, id)
		capability := settingCapabilityOf(reconnected, route.Route.CapabilityInstance)
		if !ok || capability.InstanceID == previous.InstanceID || capability.SourceEpochID != previous.SourceEpochID {
			t.Fatalf("%s did not get a fresh capability in source epoch %s: %+v", id, previous.SourceEpochID, capability)
		}
	}
	requirePublishedSetting(t, cut, water, "32315e-2")
	requirePublishedSetting(t, cut, zone, "29465e-2")
	zoneArgument := settingQuantity(zone, "29515", -2, "unit.kelvin")
	staleZone := settingRequest(t, cut, setZoneTemperature, zoneArgument)
	write(setWaterTemperature, features.waterSetpoint, setpoint, settingQuantity(water, "32415", -2, "unit.kelvin"))
	requirePublishedSetting(t, cut, water, "32415e-2")
	h.requireNotSent(t, staleZone, "admission:revision_conflict")
	write(setZoneTemperature, features.roomSetpoint, setpoint, zoneArgument)
	requirePublishedSetting(t, cut, zone, "29515e-2")
	if setpointText(t, features.waterSetpoint) != 51 || setpointText(t, features.roomSetpoint) != 22 {
		t.Fatal("the peer did not receive the new temperatures after reconnect")
	}

	const outside = "semantic.operation.reason.outside_limit "
	h.requireNotSent(t, settingRequest(t, cut, setWaterTemperature, settingQuantity(water, "33415", -2, "unit.kelvin")),
		outside+"max=33315e-2 unit.kelvin origin=device_query")
	h.requireNotSent(t, settingRequest(t, cut, setZoneTemperature, settingQuantity(zone, "27715", -2, "unit.kelvin")),
		outside+"min=27815e-2 unit.kelvin origin=device_query")

	mode := []model.FunctionType{model.FunctionTypeHvacSystemFunctionListData}
	write(setWaterMode, features.water, mode, settingSymbol("thermal.mode.dhw", "off"))
	requirePublishedSetting(t, cut, "thermal.mode.dhw", "off")
	write(setZoneMode, features.room, mode, settingSymbol("thermal.mode.zone", "on"))
	requirePublishedSetting(t, cut, "thermal.mode.zone", "on")
	write(setOneTimeWater, features.water, []model.FunctionType{
		model.FunctionTypeHvacOverrunListData, model.FunctionTypeHvacSystemFunctionListData,
	}, settingSymbol("thermal.overrun.one_time_dhw", "active"))
	requirePublishedSetting(t, cut, "thermal.overrun.one_time_dhw", "active")
	if functionMode(features.water) != 2 || functionMode(features.room) != 1 ||
		overrunStatus(features.water) != model.HvacOverrunStatusTypeActive {
		t.Fatal("the peer did not receive the new modes after reconnect")
	}
}

// outputPort hands the requests of the eeBUS output relay to the host.
type outputPort struct {
	t *testing.T
	h *settingHost
}

func (port outputPort) Invoke(_ context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	return port.h.dispatch(port.t, request), nil
}

func (port outputPort) InvokeCallBound(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	return port.Invoke(ctx, request)
}

// outputWrite sends one phase current as the eeBUS output does for a peer write.
func (h *settingHost) outputWrite(t *testing.T, cut semdriver.SemanticCut, operationID, scenario string, arguments []semreg.TypedField) operations.Outcome {
	t.Helper()
	route, ok := availableSettingRouteOf(cut, operationID)
	if !ok {
		t.Fatalf("no setting route for %s", operationID)
	}
	capability := settingCapabilityOf(cut, route.Route.CapabilityInstance)
	for _, snapshot := range cut.Snapshots {
		capture := operations.Capture{Snapshot: snapshot}
		if !capture.MatchesSettingRoute(capability.Definition, string(route.For.Subject.ID), route.Route) {
			continue
		}
		outcome, err := operations.NewRelay().PeerWrite(h.ctx, outputPort{t: t, h: h}, capture, route.Operation, arguments,
			string(route.For.Subject.ID), operations.Budget{Timeout: 15 * time.Second}, "CEM", scenario)
		requireIdentity(t, err)
		return outcome
	}
	t.Fatalf("no phase current capability matches the route for %s", operationID)
	return operations.Outcome{}
}

func availableSettingCapabilities(cut semdriver.SemanticCut, definition string) []semreg.CapabilityInstance {
	var out []semreg.CapabilityInstance
	for _, snapshot := range cut.Snapshots {
		for _, capability := range snapshot.Capabilities {
			if string(capability.Definition.ID) == definition && capability.Availability == semreg.AvailabilityAvailable {
				out = append(out, capability)
			}
		}
	}
	return out
}

func TestPairedPeerPhaseCurrentSettingsSurviveReconnect(t *testing.T) {
	if !runSettingProof(t, "TestPairedPeerPhaseCurrentSettingsSurviveReconnect") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var loadControl spineapi.FeatureLocalInterface
	h := openSettingHost(t, ctx, func(peer *settingPeer) { loadControl = peer.serveCharger(t, true) })
	const allocated, recommended = "evse.limit.allocated_current_phase", "evse.limit.recommended_current_phase"
	definitions := map[string]string{
		setAllocated:   "evse.capability.set_allocated_current_phase",
		setRecommended: "evse.capability.set_recommended_current_phase",
	}
	h.awaitRoutes(t, setAllocated, setRecommended)
	initial := h.capture(t)
	before := map[string]semreg.CapabilityInstance{}
	for id, definition := range definitions {
		found := availableSettingCapabilities(initial, definition)
		if len(found) != 1 {
			t.Fatalf("%s before disconnect = %+v, want one", definition, found)
		}
		before[id] = found[0]
	}

	previous := h.disconnect(t)
	disconnected := h.capture(t)
	for id, definition := range definitions {
		if found := availableSettingCapabilities(disconnected, definition); len(found) != 0 ||
			settingCapabilityOf(disconnected, before[id].InstanceID).Availability != semreg.AvailabilityWithdrawn {
			t.Fatalf("%s was not withdrawn on disconnect: %+v", definition, found)
		}
	}
	link := h.connect(t, previous)
	h.awaitRoutes(t, setAllocated, setRecommended)
	cut := h.readySettingCut(t, link)
	for id, definition := range definitions {
		found := availableSettingCapabilities(cut, definition)
		route, available := availableSettingRouteOf(cut, id)
		if len(found) != 1 || found[0].InstanceID == before[id].InstanceID || found[0].SourceEpochID != before[id].SourceEpochID ||
			!available || route.Route.CapabilityInstance != found[0].InstanceID {
			t.Fatalf("%s after reconnect = %+v, want one fresh capability and route in source epoch %s", definition, found, before[id].SourceEpochID)
		}
	}

	for _, write := range []struct {
		operation, scenario, fact, amperes string
		limit                              model.LoadControlLimitIdType
		current                            float64
	}{
		{setAllocated, "OPEV-003", allocated, "13", 1, 13},
		{setRecommended, "OSCEV-003", recommended, "7", 2, 7},
	} {
		nextCut := h.watchReadback(t, link, loadControl, model.FunctionTypeLoadControlLimitListData)
		sent := h.peer.writes.Load()
		outcome := h.outputWrite(t, cut, write.operation, write.scenario, settingPhase(write.fact, write.amperes))
		if outcome.Reply != operations.ReplyACK || outcome.Delivery != operation.DeliverySent {
			t.Fatalf("%s through the output = %+v, want an accepted write", write.operation, outcome)
		}
		if got := h.peer.writes.Load(); got != sent+1 {
			t.Fatalf("%s: native writes = %d, want 1", write.operation, got-sent)
		}
		if got := phaseCurrent(loadControl, write.limit); got != write.current {
			t.Fatalf("%s at the peer = %v, want %v", write.operation, got, write.current)
		}
		cut = nextCut()
		requirePresentSetting(t, cut, write.fact, write.amperes+"e0")
	}
}

func TestPairedPeerWithoutLimitsReceivesHeatingSettings(t *testing.T) {
	if !runSettingProof(t, "TestPairedPeerWithoutLimitsReceivesHeatingSettings") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var features heatingFeatures
	h := openSettingHost(t, ctx, func(peer *settingPeer) { features = peer.serveHeating(t, false) })
	h.awaitRoutes(t, setWaterTemperature, setZoneTemperature)
	cut := h.capture(t)
	for _, id := range []string{setWaterTemperature, setZoneTemperature} {
		if got := settingLimitsText(t, cut, id); got != "none" {
			t.Fatalf("%s limits = %s, want none", id, got)
		}
	}
	water, zone := "thermal.setpoint.dhw_temperature_setpoint", "thermal.setpoint.temperature_setpoint"
	h.accepted(t, setWaterTemperature, settingQuantity(water, "36815", -2, "unit.kelvin"))
	h.published(t, water, "36815e-2")
	h.accepted(t, setZoneTemperature, settingQuantity(zone, "31315", -2, "unit.kelvin"))
	h.published(t, zone, "31315e-2")
	if setpointText(t, features.waterSetpoint) != 95 || setpointText(t, features.roomSetpoint) != 40 {
		t.Fatal("the peer did not receive the requested temperatures")
	}
	h.refused(t, setWaterTemperature, settingQuantity(water, "37215", -2, "unit.kelvin"))
	h.refused(t, setZoneTemperature, settingQuantity(zone, "31815", -2, "unit.kelvin"))
}

func TestPairedPeerReceivesNewPhaseCurrents(t *testing.T) {
	if !runSettingProof(t, "TestPairedPeerReceivesNewPhaseCurrents") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var loadControl spineapi.FeatureLocalInterface
	h := openSettingHost(t, ctx, func(peer *settingPeer) { loadControl = peer.serveCharger(t, true) })
	h.awaitRoutes(t, setAllocated, setRecommended)
	const limits = "device_query 6e0 unit.ampere 16e0 unit.ampere"
	cut := h.capture(t)
	for _, id := range []string{setAllocated, setRecommended} {
		if got := settingLimitsText(t, cut, id); got != limits {
			t.Fatalf("%s limits = %s, want %s", id, got, limits)
		}
	}
	const allocated, recommended = "evse.limit.allocated_current_phase", "evse.limit.recommended_current_phase"
	h.accepted(t, setAllocated, settingPhase(allocated, "13")...)
	if got := phaseCurrent(loadControl, 1); got != 13 {
		t.Fatalf("allocated current at the peer = %v", got)
	}
	h.presentPublished(t, allocated, "13e0")
	h.accepted(t, setRecommended, settingPhase(recommended, "7")...)
	if got := phaseCurrent(loadControl, 2); got != 7 {
		t.Fatalf("recommended current at the peer = %v", got)
	}
	h.presentPublished(t, recommended, "7e0")
	const outside = "semantic.operation.reason.outside_limit "
	h.notSent(t, setAllocated, outside+"max=16e0 unit.ampere", settingPhase(allocated, "17")...)
	h.notSent(t, setRecommended, outside+"min=6e0 unit.ampere", settingPhase(recommended, "5")...)
	h.refused(t, setAllocated, settingPhase(allocated, "14")...)
	if got := phaseCurrent(loadControl, 1); got != 13 {
		t.Fatalf("a refused write changed the allocated current to %v", got)
	}
}

func TestPairedPeerWithoutLimitsReceivesPhaseCurrents(t *testing.T) {
	if !runSettingProof(t, "TestPairedPeerWithoutLimitsReceivesPhaseCurrents") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var loadControl spineapi.FeatureLocalInterface
	h := openSettingHost(t, ctx, func(peer *settingPeer) { loadControl = peer.serveCharger(t, false) })
	h.awaitRoutes(t, setAllocated, setRecommended)
	if got := settingLimitsText(t, h.capture(t), setAllocated); got != "none" {
		t.Fatalf("limits = %s, want none", got)
	}
	const allocated = "evse.limit.allocated_current_phase"
	h.accepted(t, setAllocated, settingPhase(allocated, "32")...)
	if got := phaseCurrent(loadControl, 1); got != 32 {
		t.Fatalf("allocated current at the peer = %v", got)
	}
	h.presentPublished(t, allocated, "32e0")
	h.refused(t, setAllocated, settingPhase(allocated, "41")...)
}
