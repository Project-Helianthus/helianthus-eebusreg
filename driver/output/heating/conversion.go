// Package heating publishes SemReg heating facts and routes eeBUS peer writes.
package heating

import (
	"math/big"
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const kelvin = "unit.kelvin"

func inCelsius(value semreg.Value) *model.ScaledNumberType {
	if value.Kind != semreg.ValueQuantity || value.Quantity == nil || value.Quantity.Unit != kelvin {
		return nil
	}
	number := value.Quantity.Number
	if number.Validate() != nil {
		return nil
	}
	coefficient, exponent := shiftTemperature(number.Coefficient, number.Exponent10, -27315)
	mantissa, err := strconv.ParseInt(coefficient, 10, 64)
	if err != nil {
		return nil
	}
	return scaled(mantissa, exponent)
}

func inKelvin(value *model.ScaledNumberType) semreg.Value {
	if value == nil || value.Number == nil {
		return semreg.Value{}
	}
	coefficient, exponent := shiftTemperature(strconv.FormatInt(int64(*value.Number), 10), scaleOrZero(value), 27315)
	number := semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}
	if number.Validate() != nil {
		return semreg.Value{}
	}
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Unit: kelvin, Number: number}}
}

func scaleOrZero(value *model.ScaledNumberType) int32 {
	if value.Scale == nil {
		return 0
	}
	return int32(*value.Scale)
}

func shiftTemperature(coefficient string, exponent int32, offset int64) (string, int32) {
	scale := min(exponent, -2)
	value, _ := new(big.Int).SetString(coefficient, 10)
	value.Mul(value, powerOfTen(exponent-scale))
	value.Add(value, new(big.Int).Mul(big.NewInt(offset), powerOfTen(-2-scale)))
	if value.Sign() == 0 {
		return "0", 0
	}
	digits := value.String()
	trimmed := strings.TrimRight(digits, "0")
	return trimmed, scale + int32(len(digits)-len(trimmed))
}

func powerOfTen(exponent int32) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exponent)), nil)
}

func scaled(coefficient int64, exponent int32) *model.ScaledNumberType {
	return &model.ScaledNumberType{Number: ptr(model.NumberType(coefficient)), Scale: ptr(model.ScaleType(exponent))}
}

func ptr[T any](value T) *T { return &value }
