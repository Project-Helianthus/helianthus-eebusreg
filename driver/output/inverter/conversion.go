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
