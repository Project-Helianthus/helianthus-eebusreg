package base

import (
	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func lensValue(element string, value semreg.Value) eebusruntime.LensValue {
	out := eebusruntime.LensValue{Kind: string(value.Kind)}
	if value.Quantity != nil {
		out.Coefficient = value.Quantity.Number.Coefficient
		out.Exponent = value.Quantity.Number.Exponent10
	}
	if value.Boolean != nil {
		out.Boolean = *value.Boolean
	}
	if value.Text != nil {
		out.Text = *value.Text
	}
	if value.Symbol != nil {
		out.Symbol = value.Symbol.Token
	}
	for _, symbol := range value.Symbols {
		if symbol.Known && symbol.Namespace == semreg.DefinitionID(element) {
			out.Symbols = append(out.Symbols, symbol.Token)
		}
	}
	return out
}

func lensQuality(quality semreg.Quality) eebusruntime.LensQuality {
	return eebusruntime.LensQuality{
		Assertion:     string(quality.Assertion),
		Qualification: string(quality.Qualification),
		Promotion:     string(quality.Promotion),
		Validity:      string(quality.Validity),
		Availability:  string(quality.Availability),
		Freshness:     string(quality.Freshness),
	}
}

func quantityUnit(value semreg.Value) string {
	if value.Quantity == nil {
		return ""
	}
	return string(value.Quantity.Unit)
}
