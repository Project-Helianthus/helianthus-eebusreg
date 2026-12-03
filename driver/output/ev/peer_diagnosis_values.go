package ev

import (
	"strconv"
	"strings"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spine "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type peerDiagnosisValue = struct {
	Field string
	Value semreg.Value
}

func vehiclePeerValues(data any, limit time.Duration, partial, deleted bool) (present []peerDiagnosisValue, absent []string) {
	if deleted {
		return nil, nil
	}
	switch native := data.(type) {
	case *spine.DeviceDiagnosisHeartbeatDataType:
		var values []peerDiagnosisValue
		if stamp := native.Timestamp; stamp != nil {
			if parsed, err := time.Parse(time.RFC3339Nano, string(*stamp)); err == nil {
				nanos := parsed.UnixNano()
				if time.Unix(0, nanos).Equal(parsed) {
					values = append(values, peerDiagnosisValue{"timestamp", semreg.Value{
						Kind: semreg.ValueTime,
						Time: &semreg.TimePoint{UnixNanoseconds: semreg.Int64(strconv.FormatInt(nanos, 10)), ClockID: "clock.utc", UncertaintyNS: "0"},
					}})
				}
			}
		}
		if counter := native.HeartbeatCounter; counter != nil {
			values = append(values, peerDiagnosisValue{"counter", peerDiagnosisQuantity(strconv.FormatUint(*counter, 10), 0, "unit.one")})
		}
		if timeout := native.HeartbeatTimeout; timeout != nil && strings.HasPrefix(string(*timeout), "PT") {
			if elapsed, err := timeout.GetTimeDuration(); err == nil && elapsed > 0 && elapsed <= limit {
				coefficient, exponent := strconv.FormatInt(int64(elapsed), 10), -9
				for exponent < 0 && strings.HasSuffix(coefficient, "0") {
					coefficient = strings.TrimSuffix(coefficient, "0")
					exponent++
				}
				values = append(values, peerDiagnosisValue{"timeout", peerDiagnosisQuantity(coefficient, exponent, "unit.second")})
			}
		}
		return values, nil
	case *spine.DeviceDiagnosisStateDataType:
		var values []peerDiagnosisValue
		if state := native.OperatingState; state != nil {
			var token string
			switch *state {
			case spine.DeviceDiagnosisOperatingStateTypeNormalOperation:
				token = "normal_operation"
			case spine.DeviceDiagnosisOperatingStateTypeFailure:
				token = "failure"
			}
			if token != "" {
				values = append(values, peerDiagnosisValue{"operating_state", semreg.Value{
					Kind:   semreg.ValueSymbol,
					Symbol: &semreg.Symbol{Namespace: coordination + "peer.operating_state", Token: token, Known: true},
				}})
			}
		}
		if code := native.LastErrorCode; code != nil {
			text := string(*code)
			return append(values, peerDiagnosisValue{"last_error_code", semreg.Value{Kind: semreg.ValueText, Text: &text}}), nil
		}
		if !partial {
			return values, []string{"last_error_code"}
		}
		return values, nil
	default:
		return nil, nil
	}
}

func peerDiagnosisQuantity(coefficient string, exponent int, unit semreg.DefinitionID) semreg.Value {
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: int32(exponent)},
		Unit:   unit,
	}}
}
