// Package inverter maps SemReg inverter facts to eeBUS inverter and power-consumption monitoring data.
package inverter

import (
	"math/big"
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func scaledNumber(decimal semreg.Decimal, unit, wireUnit string) *model.ScaledNumberType {
	if decimal.Validate() != nil {
		return nil
	}
	value, ok := new(big.Rat).SetString(decimal.Coefficient + "e" + strconv.FormatInt(int64(decimal.Exponent10), 10))
	if !ok {
		return nil
	}
	switch {
	case unit == "unit.joule" && wireUnit == "Wh":
		value.Quo(value, big.NewRat(3600, 1))
	case unit == "unit.kelvin" && wireUnit == "degC":
		value.Sub(value, big.NewRat(27315, 100))
	case unit == "unit.ratio" && wireUnit == "pct":
		value.Mul(value, big.NewRat(100, 1))
	}
	for scale := -128; scale <= 127; scale++ {
		if scale > 0 {
			value.Quo(value, big.NewRat(10, 1))
		}
		text := value.FloatString(max(-scale, 0))
		if scale < 0 {
			text = strings.Replace(text, ".", "", 1)
		}
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			continue
		}
		if number == 0 {
			if value.Sign() != 0 {
				return nil
			}
			scale = 0
		}
		for number != 0 && number%10 == 0 && scale < 127 {
			number /= 10
			scale++
		}
		return &model.ScaledNumberType{Number: ptr(model.NumberType(number)), Scale: ptr(model.ScaleType(scale))}
	}
	return nil
}

func directed(row measurementRow, item fact, facts []fact) semreg.Value {
	value := item.Value
	if value.Quantity == nil {
		return value
	}
	negative := negativeQuantity(value)
	switch {
	case row.produced:
		if negative {
			return semreg.Value{}
		}
		return negated(value)
	case row.follows != "":
		if value.Quantity.Number.Coefficient == "0" {
			return value
		}
		// A current is a magnitude. Without the active power of the same
		// subject its direction is unknown, so no number is sent.
		power, present := selected(facts, row.follows, item.Phase)
		if !present || power.Value.Quantity == nil || power.Value.Quantity.Number.Validate() != nil {
			return semreg.Value{}
		}
		if !negative && power.Value.Quantity.Number.Coefficient != "0" &&
			negativeQuantity(power.Value) != (row.positive != wireDirection) {
			return negated(value)
		}
	case row.positive != "" && row.positive != wireDirection:
		return negated(value)
	}
	return value
}

func negativeQuantity(value semreg.Value) bool {
	return strings.HasPrefix(value.Quantity.Number.Coefficient, "-")
}

func negated(value semreg.Value) semreg.Value {
	quantity := *value.Quantity
	if magnitude, negative := strings.CutPrefix(quantity.Number.Coefficient, "-"); negative {
		quantity.Number.Coefficient = magnitude
	} else if quantity.Number.Coefficient != "0" {
		quantity.Number.Coefficient = "-" + quantity.Number.Coefficient
	}
	value.Quantity = &quantity
	return value
}
