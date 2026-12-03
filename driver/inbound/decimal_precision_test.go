package inbound

import "testing"

func TestScaledObservationRetainsCatalogPrecision(t *testing.T) {
	converted, err := scaleDecimal("123456789012345678e-16", 1, 100)
	if err != nil {
		t.Fatalf("admitted exact percent could not be converted: %v", err)
	}
	if converted.Coefficient != "123456789012345678" || converted.Exponent10 != -18 {
		t.Fatalf("exact ratio = %+v, want 123456789012345678 × 10^-18", converted)
	}
	if _, err := scaleDecimal("123456789012345678e-17", 1, 100); err == nil {
		t.Fatal("ratio needing 19 decimal places exceeded the catalog representation")
	}
}
