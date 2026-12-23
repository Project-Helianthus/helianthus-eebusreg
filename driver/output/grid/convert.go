package grid

import (
	"math/big"
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func scaled(value semreg.Value, row quantityRow) *model.ScaledNumberType {
	if value.Kind != semreg.ValueQuantity || value.Quantity == nil || string(value.Quantity.Unit) != row.unit {
		return nil
	}
	decimal := value.Quantity.Number
	if decimal.Validate() != nil {
		return nil
	}
	if row.conversion == identity {
		number, err := strconv.ParseInt(decimal.Coefficient, 10, 64)
		if err != nil {
			return nil
		}
		return scaledNumber(number, int(decimal.Exponent10))
	}
	number, ok := new(big.Rat).SetString(decimal.Coefficient + "e" + strconv.Itoa(int(decimal.Exponent10)))
	if !ok {
		return nil
	}
	switch row.conversion {
	case wattHours:
		number.Quo(number, big.NewRat(3600, 1))
	case percent:
		if number.Sign() < 0 || number.Cmp(big.NewRat(1, 1)) > 0 {
			return nil
		}
		number.Mul(number, big.NewRat(100, 1))
	}
	if number.Sign() == 0 {
		return scaledNumber(0, 0)
	}
	for scale := -128; scale <= 127; scale++ {
		if scale > 0 {
			number.Quo(number, big.NewRat(10, 1))
		}
		coefficient, err := strconv.ParseInt(strings.Replace(number.FloatString(max(-scale, 0)), ".", "", 1), 10, 64)
		if err == nil {
			if coefficient == 0 {
				return nil
			}
			for coefficient%10 == 0 && scale < 127 {
				coefficient /= 10
				scale++
			}
			return scaledNumber(coefficient, scale)
		}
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

func scaledNumber(number int64, scale int) *model.ScaledNumberType {
	return &model.ScaledNumberType{Number: ptr(model.NumberType(number)), Scale: ptr(model.ScaleType(scale))}
}
