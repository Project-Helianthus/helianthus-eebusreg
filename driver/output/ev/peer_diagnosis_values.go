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
		if native.Timestamp != nil {
			if stamp := peerDiagnosisTimestamp(*native.Timestamp); stamp != nil {
				present = append(present, peerDiagnosisValue{"timestamp", semreg.Value{Kind: semreg.ValueTime, Time: stamp}})
			} else {
				absent = append(absent, "timestamp")
			}
		} else if !partial {
			absent = append(absent, "timestamp")
		}
		if counter := native.HeartbeatCounter; counter != nil {
			present = append(present, peerDiagnosisValue{"counter", peerDiagnosisQuantity(strconv.FormatUint(*counter, 10), 0, "unit.one")})
		} else if !partial {
			absent = append(absent, "counter")
		}
		if native.HeartbeatTimeout != nil {
			if timeout, ok := peerDiagnosisTimeout(*native.HeartbeatTimeout, limit); ok {
				present = append(present, peerDiagnosisValue{"timeout", timeout})
			} else {
				absent = append(absent, "timeout")
			}
		} else if !partial {
			absent = append(absent, "timeout")
		}
		return present, absent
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
			} else {
				absent = append(absent, "operating_state")
			}
		} else if !partial {
			absent = append(absent, "operating_state")
		}
		if code := native.LastErrorCode; code != nil {
			text := string(*code)
			return append(values, peerDiagnosisValue{"last_error_code", semreg.Value{Kind: semreg.ValueText, Text: &text}}), absent
		}
		if !partial {
			return values, append(absent, "last_error_code")
		}
		return values, absent
	default:
		return nil, nil
	}
}

func peerDiagnosisTimestamp(raw spine.AbsoluteOrRelativeTimeType) *semreg.TimePoint {
	parsed, err := time.Parse(time.RFC3339Nano, string(raw))
	if err != nil {
		return nil
	}
	nanos := parsed.UnixNano()
	if !time.Unix(0, nanos).Equal(parsed) {
		return nil
	}
	return &semreg.TimePoint{UnixNanoseconds: semreg.Int64(strconv.FormatInt(nanos, 10)), ClockID: "clock.utc", UncertaintyNS: "0"}
}

func peerDiagnosisTimeout(raw spine.DurationType, limit time.Duration) (semreg.Value, bool) {
	if !strings.HasPrefix(string(raw), "PT") {
		return semreg.Value{}, false
	}
	elapsed, err := raw.GetTimeDuration()
	if err != nil || elapsed <= 0 || elapsed > limit {
		return semreg.Value{}, false
	}
	coefficient, exponent := strconv.FormatInt(int64(elapsed), 10), -9
	for exponent < 0 && strings.HasSuffix(coefficient, "0") {
		coefficient = strings.TrimSuffix(coefficient, "0")
		exponent++
	}
	return peerDiagnosisQuantity(coefficient, exponent, "unit.second"), true
}

func peerDiagnosisQuantity(coefficient string, exponent int, unit semreg.DefinitionID) semreg.Value {
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: int32(exponent)},
		Unit:   unit,
	}}
}
