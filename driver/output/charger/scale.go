package charger

import (
	"math"
	"math/big"
	"strconv"
)

const maximumScaledDigits = len("9223372036854775807") + len("3600")

func energyLosses(result Result) []string {
	var loss []string
	for _, fact := range result.Facts {
		name, ok := inexactEnergy(fact, result.MissingElements)
		if !ok || listed(loss, name) {
			continue
		}
		loss = append(loss, name)
	}
	return loss
}

func inexactEnergy(fact quantityFact, missing []string) (string, bool) {
	produced := false
	switch fact.Element {
	case elementLifetime:
	case elementExported:
		produced = true
	default:
		return "", false
	}
	if listed(missing, fact.Element) || fact.Kind != kindQuantity || fact.Unit != unitJoule {
		return "", false
	}
	integer, ok := new(big.Int).SetString(fact.Coefficient, 10)
	if !ok || (produced && integer.Sign() < 0) {
		return "", false
	}
	if !scaledExponent(integer, fact.Exponent) {
		return fact.Element, true
	}
	rat := decimalRat(integer, fact.Exponent)
	rat.Quo(rat, big.NewRat(3600, 1))
	if produced {
		rat.Neg(rat)
	}
	if _, _, exact := ratToScaled(rat); exact {
		return "", false
	}
	return fact.Element, true
}

func copyScaled(coefficient string, exponent int32) (int64, int8, bool) {
	if exponent < math.MinInt8 || exponent > math.MaxInt8 {
		return 0, 0, false
	}
	number, err := strconv.ParseInt(coefficient, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return number, int8(exponent), true
}

func jouleToWattHour(coefficient string, exponent int32, produced bool) (int64, int8, bool) {
	integer, ok := new(big.Int).SetString(coefficient, 10)
	if !ok || (produced && integer.Sign() < 0) || !scaledExponent(integer, exponent) {
		return 0, 0, false
	}
	rat := decimalRat(integer, exponent)
	rat.Quo(rat, big.NewRat(3600, 1))
	if produced {
		rat.Neg(rat)
	}
	return ratToScaled(rat)
}

func scaledExponent(integer *big.Int, exponent int32) bool {
	if exponent == 0 || integer.Sign() == 0 {
		return true
	}
	magnitude := int64(exponent) + int64(len(new(big.Int).Abs(integer).String()))
	return magnitude >= -math.MaxInt8 && magnitude <= int64(math.MaxInt8+maximumScaledDigits)
}

func decimalRat(integer *big.Int, exponent int32) *big.Rat {
	rat := new(big.Rat).SetInt(integer)
	if exponent == 0 || integer.Sign() == 0 {
		return rat
	}
	abs := int64(exponent)
	if abs < 0 {
		abs = -abs
	}
	pow := new(big.Int).Exp(big.NewInt(10), big.NewInt(abs), nil)
	scale := new(big.Rat).SetInt(pow)
	if exponent > 0 {
		return rat.Mul(rat, scale)
	}
	return rat.Quo(rat, scale)
}

func ratToScaled(rat *big.Rat) (int64, int8, bool) {
	if rat == nil {
		return 0, 0, false
	}
	negative := rat.Sign() < 0
	num := new(big.Int).Abs(rat.Num())
	den := new(big.Int).Set(rat.Denom())
	twos := 0
	for den.Bit(0) == 0 && den.Cmp(big.NewInt(0)) > 0 {
		den.Rsh(den, 1)
		twos++
	}
	fives := 0
	five := big.NewInt(5)
	mod := new(big.Int)
	for den.Cmp(big.NewInt(1)) > 0 {
		mod.Mod(den, five)
		if mod.Sign() != 0 {
			break
		}
		den.Quo(den, five)
		fives++
	}
	// A repeating watt-hour quotient is still a counter. Serve the finest
	// scaled number that fits instead of dropping the reading.
	if den.Cmp(big.NewInt(1)) != 0 {
		return roundScaled(rat)
	}
	scale := twos
	if fives > scale {
		scale = fives
	}
	if twos < scale {
		num.Mul(num, new(big.Int).Exp(big.NewInt(2), big.NewInt(int64(scale-twos)), nil))
	}
	if fives < scale {
		num.Mul(num, new(big.Int).Exp(five, big.NewInt(int64(scale-fives)), nil))
	}
	ten := big.NewInt(10)
	for scale > 0 {
		mod.Mod(num, ten)
		if mod.Sign() != 0 {
			break
		}
		num.Quo(num, ten)
		scale--
	}
	// A whole watt-hour integer can exceed int64 while number * 10^scale still
	// fits. Shift exact factors of ten into a positive scale until the
	// coefficient fits, and keep a value that does not divide evenly unknown.
	for !num.IsInt64() {
		if scale <= -math.MaxInt8 {
			return 0, 0, false
		}
		mod.Mod(num, ten)
		if mod.Sign() != 0 {
			return 0, 0, false
		}
		num.Quo(num, ten)
		scale--
	}
	if scale > math.MaxInt8 || scale < -math.MaxInt8 {
		return 0, 0, false
	}
	number := num.Int64()
	if negative {
		number = -number
	}
	return number, int8(-scale), true
}

// roundScaled rounds a non-terminating quotient half away from zero to the
// finest scale whose coefficient fits in int64.
func roundScaled(rat *big.Rat) (int64, int8, bool) {
	if rat == nil || rat.Sign() == 0 {
		return 0, 0, false
	}
	negative := rat.Sign() < 0
	num := new(big.Int).Abs(rat.Num())
	den := new(big.Int).Set(rat.Denom())
	limit := big.NewInt(math.MaxInt64)
	for places := 127; places >= -127; places-- {
		coefficient, ok := roundPlaces(num, den, places)
		if !ok {
			continue
		}
		if coefficient.Sign() == 0 {
			return 0, 0, false
		}
		if coefficient.Cmp(limit) > 0 {
			continue
		}
		number, scale, ok := trimmedScale(coefficient, places)
		if !ok {
			return 0, 0, false
		}
		if negative {
			number = -number
		}
		return number, scale, true
	}
	return 0, 0, false
}

func roundPlaces(num, den *big.Int, places int) (*big.Int, bool) {
	numerator := new(big.Int).Set(num)
	denominator := new(big.Int).Set(den)
	if places >= 0 {
		numerator.Mul(numerator, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil))
	} else {
		denominator.Mul(denominator, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-places)), nil))
	}
	if denominator.Sign() == 0 {
		return nil, false
	}
	quotient, remainder := new(big.Int).QuoRem(numerator, denominator, new(big.Int))
	remainder.Lsh(remainder, 1)
	if remainder.Cmp(denominator) >= 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	return quotient, true
}

func trimmedScale(coefficient *big.Int, places int) (int64, int8, bool) {
	ten := big.NewInt(10)
	mod := new(big.Int)
	for places > -127 {
		mod.Mod(coefficient, ten)
		if mod.Sign() != 0 {
			break
		}
		coefficient.Quo(coefficient, ten)
		places--
	}
	if places > math.MaxInt8 || places < -math.MaxInt8 || !coefficient.IsInt64() {
		return 0, 0, false
	}
	return coefficient.Int64(), int8(-places), true
}
