package operations

import (
	"sort"
	"strconv"
	"strings"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func requestFor(capture Capture, call relayCall, timeout time.Duration) (semdriver.OperationRequest, Outcome, bool) {
	capability, ok := admittedCapability(capture.Snapshot, semreg.DefinitionRef{
		Pack: call.operation.Pack, ID: semreg.DefinitionID(call.capability), Version: call.operation.Version,
	}, call.target)
	if !ok {
		return semdriver.OperationRequest{}, unknownOutcome(reasonCapability), true
	}
	arguments := append([]semreg.TypedField(nil), call.arguments...)
	if arguments == nil {
		arguments = []semreg.TypedField{}
	}
	return semdriver.OperationRequest{
		AssetID:                            capability.AssetID,
		BindingID:                          capability.BindingID,
		CapabilityInstanceID:               capability.InstanceID,
		Operation:                          call.operation,
		Arguments:                          arguments,
		ExpectedSemanticRevision:           capture.Snapshot.Revisions.Semantic,
		ExpectedCapabilityRevision:         capture.Snapshot.Revisions.Capabilities,
		ExpectedCapabilityInstanceRevision: capability.Revision,
		ExpectedDriverGeneration:           capability.DriverGeneration,
		ExpectedSourceEpochID:              capability.SourceEpochID,
		Preconditions:                      []operation.Precondition{},
		Timeout:                            timeout,
	}, Outcome{}, false
}

// MatchesSettingRoute reports whether dispatch would select the capability of route
// for the given definition and resource.
func (c Capture) MatchesSettingRoute(definition semreg.DefinitionRef, resource string, route operation.Route) bool {
	capability, ok := admittedCapability(c.Snapshot, definition, resource)
	return ok && capability.InstanceID == route.CapabilityInstance &&
		capability.ServiceInstance == route.ServiceInstance && capability.BindingID == route.BindingID &&
		capability.SourceEpochID == route.SourceEpochID && capability.DriverGeneration == route.DriverGeneration
}

func admittedCapability(snapshot semreg.Snapshot, definition semreg.DefinitionRef, resource string) (semreg.CapabilityInstance, bool) {
	services := map[semreg.ServiceInstanceID]semreg.ServiceInstance{}
	for _, service := range snapshot.Services {
		services[service.InstanceID] = service
	}
	var found semreg.CapabilityInstance
	count := 0
	for _, capability := range snapshot.Capabilities {
		if capability.Definition != definition {
			continue
		}
		if capability.Qualification != semreg.QualificationQualified || capability.Availability != semreg.AvailabilityAvailable {
			continue
		}
		service, ok := services[capability.ServiceInstance]
		if !ok || service.Resource == nil || string(*service.Resource) != resource {
			continue
		}
		if service.Qualification != semreg.QualificationQualified || service.Availability != semreg.AvailabilityAvailable {
			continue
		}
		found = capability
		count++
	}
	if count != 1 {
		return semreg.CapabilityInstance{}, false
	}
	return found, true
}

func canonicalArguments(arguments []semreg.TypedField) ([]semreg.TypedField, bool) {
	if arguments == nil {
		return nil, false
	}
	copied := append([]semreg.TypedField(nil), arguments...)
	sort.Slice(copied, func(i, j int) bool { return copied[i].ID < copied[j].ID })
	for index := 1; index < len(copied); index++ {
		if copied[index-1].ID == copied[index].ID {
			return nil, false
		}
	}
	return copied, true
}

func argumentKey(arguments []semreg.TypedField) string {
	var builder strings.Builder
	for _, argument := range arguments {
		builder.WriteString(string(argument.ID))
		builder.WriteByte(0)
		builder.WriteString(string(argument.Value.Kind))
		builder.WriteByte(0)
		if argument.Value.Boolean != nil {
			if *argument.Value.Boolean {
				builder.WriteString("1")
			} else {
				builder.WriteString("0")
			}
		}
		if argument.Value.Quantity != nil {
			builder.WriteString(argument.Value.Quantity.Number.Coefficient)
			builder.WriteByte(0)
			builder.WriteString(strconv.FormatInt(int64(argument.Value.Quantity.Number.Exponent10), 10))
			builder.WriteByte(0)
			builder.WriteString(string(argument.Value.Quantity.Unit))
		}
		builder.WriteByte(0)
	}
	return builder.String()
}

func mapResult(result semdriver.OperationResult, err error) Outcome {
	if err != nil {
		return unknownOutcome(reasonOperations)
	}
	switch string(result.Status) {
	case string(RouteResultAccepted):
		return Outcome{Result: RouteResultAccepted, Report: ReportAccepted, Reply: ReplyACK, Reason: result.Reason}
	case string(RouteResultProtocolAck):
		return Outcome{Result: RouteResultProtocolAck, Report: ReportAccepted, Reply: ReplyACK, Reason: result.Reason}
	case string(RouteResultReadbackConfirmed):
		return Outcome{Result: RouteResultReadbackConfirmed, Report: ReportApplied, Reply: ReplyACK, Reason: result.Reason}
	case string(RouteResultFailed):
		return Outcome{Result: RouteResultFailed, Report: ReportRejected, Reply: ReplyNACK, Reason: result.Reason}
	case string(RouteResultRefused), "rejected":
		return Outcome{Result: RouteResultRefused, Report: ReportRejected, Reply: ReplyNACK, Reason: result.Reason}
	default:
		outcome := unknownOutcome(reasonOperations)
		if result.Reason != "" {
			outcome.Reason = result.Reason
		}
		outcome.Result = RouteResultUnknown
		return outcome
	}
}

func admittedStatus(status string) bool {
	switch status {
	case string(RouteResultAccepted), string(RouteResultProtocolAck), string(RouteResultReadbackConfirmed):
		return true
	default:
		return false
	}
}

type argumentMemory int

const (
	argumentKeep argumentMemory = iota
	argumentStore
	argumentDrop
)

func argumentMemoryFor(result semdriver.OperationResult, err error) argumentMemory {
	if err != nil {
		return argumentKeep
	}
	if admittedStatus(string(result.Status)) {
		return argumentStore
	}
	// The write may have reached the device, so the remembered argument is no longer known.
	if result.Delivery == operation.DeliveryUnknown ||
		(result.Delivery == operation.DeliverySent && string(result.Status) == string(RouteResultUnknown)) {
		return argumentDrop
	}
	return argumentKeep
}
