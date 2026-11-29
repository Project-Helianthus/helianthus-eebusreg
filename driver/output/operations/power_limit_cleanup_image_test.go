package operations

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestPowerLimitShortLeadingSpliceCleanupKeepsProductionDuration(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	tornResource := "a"
	productionResource := "resource.synthetic.production.limit"
	service := openDeclared(t, directory, tornResource, UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, productionResource, UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeFailsafe(t, service, at, 900, 3*time.Hour)
	acknowledgeFailsafe(t, otherService, at, 700, 4*time.Hour)
	acknowledged, err := os.ReadFile(directory + "/power-limit-configuration")
	if err != nil {
		t.Fatal(err)
	}
	_, afterHeader, found := bytes.Cut(acknowledged, []byte{'\n'})
	firstRecord, _, _ := bytes.Cut(afterHeader, []byte{'\n'})
	if !found || !bytes.HasPrefix(firstRecord, []byte(tornResource+" ")) {
		t.Fatalf("affected binding does not sort first: %q", firstRecord)
	}
	durationLine := []byte(fmt.Sprintf("%s production duration %d", productionResource, (4 * time.Hour).Nanoseconds()))
	cleanupWrites := 0
	publications := 0
	installTornRestoreFault(t, tornRestoreFault{
		restore: writeOneDifferingByte,
		kept: func(file *os.File, payload []byte) (int, error) {
			cleanupWrites++
			if cleanupWrites > 1 {
				return 0, errors.New("later cleanup write failed")
			}
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return 0, readErr
			}
			if len(payload) < 2 || payload[len(payload)-1] != '\n' || bytes.HasPrefix(image, payload) || !wholeConfigurationLine(image, durationLine) {
				t.Fatalf("cleanup payload = %q, image %q", payload, image)
			}
			written, writeErr := file.WriteAt(payload[:len(payload)-1], 0)
			if writeErr != nil {
				return written, writeErr
			}
			if written != len(payload)-1 {
				t.Fatalf("cleanup wrote %d bytes, want %d", written, len(payload)-1)
			}
			damaged, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return written, readErr
			}
			if wholeConfigurationLine(damaged, durationLine) {
				t.Fatal("short cleanup left an intact production duration line")
			}
			if _, loadErr := loadConfiguration(directory); loadErr == nil {
				t.Fatal("short cleanup left a store the next open can load")
			}
			return written, errors.New("cleanup write failed")
		},
	})
	previousPublication := republishKeptConfiguration
	republishKeptConfiguration = func(string, string, []byte, bool) error {
		publications++
		return errors.New("publication failed")
	}
	t.Cleanup(func() { republishKeptConfiguration = previousPublication })
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("leading splice err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the short cleanup write")
	}
	if cleanupWrites < 1 || publications < 1 {
		t.Fatalf("cleanup writes = %d, publications = %d", cleanupWrites, publications)
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatalf("shared store after short cleanup err = %v, payload %q", readErr, payload)
	}
	if stringsContainsPower(payload, "9100") || stringsContainsPower(payload, "1100") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	reloaded, err := Open(directory, tornResource, UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open torn binding err = %v, payload %q", err, payload)
	}
	if reloaded.Failsafe().Watts == 9100 {
		t.Fatalf("open returned 9100 W from %q", payload)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(815))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, failsafeDurationMinimum)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginRangeMinimum)
	other, err := Open(directory, productionResource, UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open production err = %v, payload %q", err, payload)
	}
	requireEqual(t, "production watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "production duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "production power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "production duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "production obligation", other.Obligation().Watts, int64(700))
}

func TestPowerLimitSpacedProductionPowerSurvivesFailedConsumptionWrite(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.first", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeFailsafe(t, service, at, 900, 3*time.Hour)
	acknowledgeFailsafe(t, otherService, at, 700, 4*time.Hour)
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
	installTornRestoreFault(t, tornRestoreFault{restore: writeOneDifferingByte})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("spaced production write err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the production line was spaced")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	requireEqual(t, "live production watts", otherService.Failsafe().Watts, int64(700))
	stored, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatalf("shared store after spaced line err = %v, payload %q", readErr, stored)
	}
	if stringsContainsPower(stored, "9100") || stringsContainsPower(stored, "1100") {
		t.Fatalf("spliced failsafe published: %q", stored)
	}
	if !bytes.Contains(stored, original) && !bytes.Contains(stored, spaced) {
		t.Fatalf("production power missing: %q", stored)
	}
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open production err = %v, payload %q", err, stored)
	}
	requireEqual(t, "production watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "production duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "production power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "production duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "production obligation", other.Obligation().Watts, int64(700))
	reloaded, err := Open(directory, "resource.synthetic.first", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open torn binding err = %v, payload %q", err, stored)
	}
	if reloaded.Failsafe().Watts == 9100 {
		t.Fatalf("open returned 9100 W from %q", stored)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(815))
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
}

func wholeConfigurationLine(payload, line []byte) bool {
	if len(line) == 0 || bytes.Contains(line, []byte{'\n'}) {
		return false
	}
	if bytes.HasPrefix(payload, line) && (len(payload) == len(line) || payload[len(line)] == '\n') {
		return true
	}
	bounded := make([]byte, 0, len(line)+2)
	bounded = append(bounded, '\n')
	bounded = append(bounded, line...)
	bounded = append(bounded, '\n')
	if bytes.Contains(payload, bounded) {
		return true
	}
	return len(payload) > len(line) && payload[len(payload)-len(line)-1] == '\n' && bytes.HasSuffix(payload, line)
}
