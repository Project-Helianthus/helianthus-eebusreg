package ev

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
	case jouleToWattHour:
		number.Quo(number, big.NewRat(3600, 1))
	case ratioToPercent:
		if number.Sign() < 0 || number.Cmp(big.NewRat(1, 1)) > 0 {
			return nil
		}
		number.Mul(number, big.NewRat(100, 1))
	}
	return scaledRational(number, -128)
}

func scaledRational(number *big.Rat, scale int) *model.ScaledNumberType {
	if number.Sign() == 0 {
		return scaledNumber(0, 0)
	}
	for ; scale <= 127; scale++ {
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

func scaledNumber(number int64, scale int) *model.ScaledNumberType {
	return &model.ScaledNumberType{Number: ptr(model.NumberType(number)), Scale: ptr(model.ScaleType(scale))}
}
