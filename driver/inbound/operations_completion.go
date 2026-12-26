package inbound

import (
	"strconv"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func answered(at semreg.TimePoint, operationID string, reply *uint) (driver.Completion, error) {
	if reply != nil && *reply != 0 {
		result, err := sent(at, operationID, "native refusal "+strconv.FormatUint(uint64(*reply), 10))
		if err != nil {
			return driver.Completion{}, err
		}
		result.Outcome = operation.OutcomeNoEffect
		result.Acknowledgement.State = operation.AckRejected
		return result, nil
	}
	result, err := sent(at, operationID, "native write")
	if reply == nil {
		result.Outcome = operation.OutcomeIndeterminate
		result.Acknowledgement = nil
	}
	return result, err
}

func notSent(at semreg.TimePoint) (driver.Completion, error) {
	return completion(false, at, "not_sent", "inbound")
}

func sent(at semreg.TimePoint, operationID, value string) (driver.Completion, error) {
	return completion(true, at, operationID, value)
}

func completion(delivered bool, at semreg.TimePoint, text, unit string) (driver.Completion, error) {
	proof, err := proofFor(text, unit)
	if err != nil {
		return driver.Completion{}, err
	}
	if at.Validate() != nil {
		at = timePoint(0)
	}
	evidence := []semreg.EvidenceRef{proof}
	started := semreg.EvaluationContext{EvaluatedAt: at, EvaluateMonotonic: monotonic(0)}
	out := driver.Completion{
		Outcome: operation.OutcomeFailedNoContact,
		Dispatch: &operation.DispatchEvidence{
			AttemptID: "attempt.inbound", Started: started, Delivery: operation.DeliveryNotSent, Evidence: evidence,
		},
		OutcomeEvidence: evidence,
	}
	if delivered {
		out.Outcome = operation.OutcomeAcknowledgedUnverified
		out.Dispatch.Delivery = operation.DeliverySent
		out.Dispatch.PossibleSideEffect = true
		out.Acknowledgement = &operation.Acknowledgement{State: operation.AckAccepted, At: at, Evidence: evidence}
	}
	return out, nil
}
