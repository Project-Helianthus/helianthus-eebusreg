package battery

import (
	"math/big"
	"strconv"
	"strings"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func convert(value semreg.Value, unit string, transform conversion) *model.ScaledNumberType {
	if value.Kind != semreg.ValueQuantity || value.Quantity == nil || value.Quantity.Unit != semreg.DefinitionID(unit) {
		return nil
	}
	decimal := value.Quantity.Number
	if decimal.Validate() != nil {
		return nil
	}
	if transform == unchanged {
		number, err := strconv.ParseInt(decimal.Coefficient, 10, 64)
		if err != nil {
			return nil
		}
		return &model.ScaledNumberType{Number: ptr(model.NumberType(number)), Scale: ptr(model.ScaleType(decimal.Exponent10))}
	}
	number, ok := new(big.Rat).SetString(decimal.Coefficient + "e" + strconv.Itoa(int(decimal.Exponent10)))
	if !ok {
		return nil
	}
	switch transform {
	case wattHours:
		number.Quo(number, big.NewRat(3600, 1))
	case celsius:
		number.Sub(number, big.NewRat(27315, 100))
	case percent:
		number.Mul(number, big.NewRat(100, 1))
	}
	for scale := -128; scale <= 127; scale++ {
		if scale > 0 {
			number.Quo(number, big.NewRat(10, 1))
		}
		text := strings.Replace(number.FloatString(max(-scale, 0)), ".", "", 1)
		coefficient, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			continue
		}
		if coefficient == 0 {
			if number.Sign() != 0 {
				return nil
			}
			scale = 0
		}
		for coefficient != 0 && coefficient%10 == 0 && scale < 127 {
			coefficient /= 10
			scale++
		}
		return &model.ScaledNumberType{Number: ptr(model.NumberType(coefficient)), Scale: ptr(model.ScaleType(scale))}
	}
	return nil
}

func scaledValue(number *model.ScaledNumberType, unit string) semreg.Value {
	if number == nil || number.Number == nil {
		return semreg.Value{}
	}
	scale := int32(0)
	if number.Scale != nil {
		scale = int32(*number.Scale)
	}
	return decimalValue(int64(*number.Number), scale, unit)
}

func decimalValue(number int64, scale int32, unit string) semreg.Value {
	if number == 0 {
		scale = 0
	}
	for number != 0 && number%10 == 0 {
		number /= 10
		scale++
	}
	decimal := semreg.Decimal{Coefficient: strconv.FormatInt(number, 10), Exponent10: scale}
	if decimal.Validate() != nil {
		return semreg.Value{}
	}
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: decimal, Unit: semreg.DefinitionID(unit)}}
}

func durationValue(duration time.Duration) semreg.Value {
	if duration < 0 {
		return semreg.Value{}
	}
	return decimalValue(int64(duration), -9, second)
}

func nativeDuration(value semreg.Value) *model.DurationType {
	number := convert(value, second, unchanged)
	if number == nil {
		return nil
	}
	nanos := big.NewInt(int64(*number.Number))
	scale := int(*number.Scale) + 9
	factor := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(max(scale, -scale))), nil)
	if scale >= 0 {
		nanos.Mul(nanos, factor)
	} else {
		remainder := new(big.Int)
		nanos.QuoRem(nanos, factor, remainder)
		if remainder.Sign() != 0 {
			return nil
		}
	}
	if !nanos.IsInt64() || nanos.Sign() < 0 {
		return nil
	}
	return model.NewDurationType(time.Duration(nanos.Int64()))
}
