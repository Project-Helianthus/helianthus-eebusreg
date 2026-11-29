package operations

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"
)

func TestPowerLimitEmptyOrWhitespaceConfigurationDoesNotStartFromFallback(t *testing.T) {
	cases := []struct {
		name     string
		payload  []byte
		resource string
		use      UseCase
		declared int64
		family   string
	}{
		{
			name:     "zero-byte",
			payload:  []byte{},
			resource: "resource.synthetic.unit",
			use:      UseCaseConsumption,
			declared: 815,
			family:   "synthetic-evse",
		},
		{
			name:     "whitespace",
			payload:  []byte(" \n\t\r\n"),
			resource: "resource.synthetic.other",
			use:      UseCaseProduction,
			declared: 640,
			family:   "synthetic-inverter",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.WriteFile(directory+"/power-limit-configuration", testCase.payload, 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(directory + "/power-limit-configuration")
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "store size", info.Size(), int64(len(testCase.payload)))
			service, err := Open(directory, testCase.resource, testCase.use, Source{
				Family:   testCase.family,
				Declared: pointer(testCase.declared),
			}, baseTime())
			if !errors.Is(err, errConfiguration) {
				t.Fatalf("%s store err = %v", testCase.name, err)
			}
			if service != nil && service.Started() {
				t.Fatalf("%s store started from fallback watts %d origin %s", testCase.name, service.Failsafe().Watts, service.Failsafe().PowerOrigin)
			}
		})
	}
}

func TestPowerLimitHeaderOnlyConfigurationDoesNotStartFromFallback(t *testing.T) {
	for _, name := range []string{"header", "header-line"} {
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			payload := []byte(configurationHeader)
			if name == "header-line" {
				payload = []byte(configurationHeader + "\n")
			}
			if err := os.WriteFile(directory+"/power-limit-configuration", payload, 0o600); err != nil {
				t.Fatal(err)
			}
			service, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
				Family:   "synthetic-evse",
				Declared: pointer(815),
			}, baseTime())
			if !errors.Is(err, errConfiguration) {
				t.Fatalf("header-only file err = %v", err)
			}
			if service != nil && service.Started() {
				t.Fatalf("header-only file started on declared watts %d", service.Failsafe().Watts)
			}
		})
	}
}

func TestPowerLimitFinalRecordWithoutNewlineStaysAcknowledged(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.first", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeConfiguration(t, service, 900, 3*time.Hour)
	acknowledgeConfiguration(t, otherService, 700, 4*time.Hour)
	acknowledged, err := os.ReadFile(directory + "/power-limit-configuration")
	if err != nil {
		t.Fatal(err)
	}
	if len(acknowledged) == 0 || acknowledged[len(acknowledged)-1] != '\n' {
		t.Fatalf("acknowledged image = %q", acknowledged)
	}
	body := acknowledged[:len(acknowledged)-1]
	lastBreak := bytes.LastIndexByte(body, '\n')
	if lastBreak < 0 || !bytes.Contains(body[lastBreak+1:], []byte(" production duration ")) {
		t.Fatalf("final record = %q", body[lastBreak+1:])
	}
	if err := os.WriteFile(directory+"/power-limit-configuration", body, 0o600); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open without a final newline err = %v", err)
	}
	requireEqual(t, "opened watts", opened.Failsafe().Watts, int64(700))
	requireEqual(t, "opened duration", opened.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "opened duration origin", opened.Failsafe().DurationOrigin, OriginEnergyGuard)
}

func TestPowerLimitSpacedProductionPowerLoads(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.first", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeConfiguration(t, service, 900, 3*time.Hour)
	acknowledgeConfiguration(t, otherService, 700, 4*time.Hour)
	original := []byte("resource.synthetic.other production power 700\n")
	spaced := []byte("resource.synthetic.other production power 700   \n")
	payload, err := os.ReadFile(directory + "/power-limit-configuration")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(payload, original) {
		t.Fatalf("acknowledged image = %q", payload)
	}
	if err := os.WriteFile(directory+"/power-limit-configuration", bytes.Replace(payload, original, spaced, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open spaced production line err = %v", err)
	}
	requireEqual(t, "spaced watts", opened.Failsafe().Watts, int64(700))
	requireEqual(t, "spaced duration", opened.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "spaced power origin", opened.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "spaced duration origin", opened.Failsafe().DurationOrigin, OriginEnergyGuard)
}
