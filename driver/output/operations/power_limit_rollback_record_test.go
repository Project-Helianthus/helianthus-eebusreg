package operations

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestPowerLimitMissingFinalNewlineKeepsProductionDuration(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.first", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeFailsafe(t, service, at, 11000, 3*time.Hour)
	acknowledgeFailsafe(t, otherService, at, 700, 4*time.Hour)
	acknowledged, err := os.ReadFile(directory + "/power-limit-configuration")
	if err != nil {
		t.Fatal(err)
	}
	durationLine := []byte(fmt.Sprintf("resource.synthetic.other production duration %d", (4 * time.Hour).Nanoseconds()))
	if len(acknowledged) == 0 || acknowledged[len(acknowledged)-1] != '\n' || !bytes.HasSuffix(acknowledged[:len(acknowledged)-1], durationLine) {
		t.Fatalf("acknowledged image = %q", acknowledged)
	}
	installTornRestoreFault(t, tornRestoreFault{
		sequential: func(file *os.File, payload []byte) (int, error) {
			if len(payload) < 2 || payload[len(payload)-1] != '\n' {
				t.Fatalf("rollback payload = %q", payload)
			}
			n, writeErr := file.Write(payload[:len(payload)-1])
			if writeErr != nil {
				return n, writeErr
			}
			if n != len(payload)-1 {
				t.Fatalf("rollback wrote %d, want %d", n, len(payload)-1)
			}
			stalled, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return n, readErr
			}
			if !bytes.Equal(stalled, payload[:len(payload)-1]) {
				t.Fatalf("stalled = %q, want the acknowledged bytes without the final newline", stalled)
			}
			lines := configurationLines(stalled)
			if len(lines) == 0 || !bytes.Equal(lines[len(lines)-1], durationLine) {
				t.Fatalf("final record dropped from %q", stalled)
			}
			return n, errors.New("stopped before the final newline")
		},
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 900)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("missing newline rollback err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the final newline was not restored")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(11000))
	requireEqual(t, "live production watts", otherService.Failsafe().Watts, int64(700))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatalf("shared store err = %v, payload %q", readErr, payload)
	}
	if bytes.Contains(payload, []byte(" power 900\n")) || !bytes.Contains(payload, []byte(" power 11000\n")) || !bytes.Contains(payload, durationLine) {
		t.Fatalf("recovered configuration = %q", payload)
	}
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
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
	reloaded, err := Open(directory, "resource.synthetic.first", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open consumption err = %v, payload %q", err, payload)
	}
	requireEqual(t, "consumption watts", reloaded.Failsafe().Watts, int64(11000))
	requireEqual(t, "consumption duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "consumption power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "consumption duration origin", reloaded.Failsafe().DurationOrigin, OriginEnergyGuard)
}

func TestPowerLimitSignedProductionPowerKeepsDuration(t *testing.T) {
	if !sameConfigurationRecord([]byte("resource.synthetic.other production power +700"), []byte("resource.synthetic.other production power 700")) {
		t.Fatal("signed production power was not the acknowledged record")
	}
	if sameConfigurationRecord([]byte("resource.synthetic.unit consumption power 900"), []byte("resource.synthetic.unit consumption power 9100")) ||
		sameConfigurationRecord([]byte("resource.synthetic.unit consumption power 900"), []byte("resource.synthetic.unit consumption power 9000")) ||
		sameConfigurationRecord([]byte("resource.synthetic.unit consumption power 900"), []byte("resource.synthetic.unit consumption power 11000")) {
		t.Fatal("spliced power matched an acknowledged record")
	}
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.first", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeFailsafe(t, service, at, 900, 3*time.Hour)
	acknowledgeFailsafe(t, otherService, at, 700, 4*time.Hour)
	original := []byte("resource.synthetic.other production power 700\n")
	signed := []byte("resource.synthetic.other production power +700\n")
	stored, err := os.ReadFile(directory + "/power-limit-configuration")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stored, original) {
		t.Fatalf("acknowledged image = %q", stored)
	}
	if err := os.WriteFile(directory+"/power-limit-configuration", bytes.Replace(stored, original, signed, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	durationLine := []byte(fmt.Sprintf("resource.synthetic.other production duration %d\n", (4 * time.Hour).Nanoseconds()))
	sawRenderedPower := false
	installTornRestoreFault(t, tornRestoreFault{
		sequential: func(file *os.File, payload []byte) (int, error) {
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return 0, readErr
			}
			if !bytes.Contains(payload, signed) || bytes.Contains(payload, original) {
				t.Fatalf("previous = %q", payload)
			}
			if !bytes.Contains(image, original) || bytes.Contains(image, signed) || !bytes.Contains(image, durationLine) {
				t.Fatalf("rendered = %q", image)
			}
			sawRenderedPower = true
			return 0, errors.New("later write failed")
		},
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("signed production write err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the production spelling changed")
	}
	if !sawRenderedPower {
		t.Fatal("rollback never compared the rendered production power")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	requireEqual(t, "live production watts", otherService.Failsafe().Watts, int64(700))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatalf("shared store err = %v, payload %q", readErr, payload)
	}
	if bytes.Contains(payload, []byte(" power 1100\n")) || bytes.Contains(payload, []byte(" power 9100")) {
		t.Fatalf("unacknowledged consumption published: %q", payload)
	}
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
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
	reloaded, err := Open(directory, "resource.synthetic.first", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open consumption err = %v, payload %q", err, payload)
	}
	requireEqual(t, "consumption watts", reloaded.Failsafe().Watts, int64(815))
	requireEqual(t, "consumption power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
	if reloaded.Failsafe().Watts == 1100 || reloaded.Failsafe().Watts == 9100 {
		t.Fatalf("open returned the unacknowledged consumption from %q", payload)
	}
}

func TestPowerLimitSameWidthInsertionSyncsKeptPrefixBeforeTruncate(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	bindingB := openDeclared(t, directory, "resource.synthetic.bbb", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, bindingB, later(at, time.Second))
	acknowledgeFailsafe(t, bindingB, at, 900, 3*time.Hour)
	bindingA := openDeclared(t, directory, "resource.synthetic.aaa", UseCaseConsumption, 400, "synthetic-evse", at)
	sendHeartbeat(t, bindingA, later(at, time.Second))
	var keptPrefix []byte
	syncedPrefix := false
	truncateCalls := 0
	previousSync := syncExactRestoredConfiguration
	previousTruncate := truncateRestoredConfiguration
	syncExactRestoredConfiguration = func(file *os.File) error {
		info, statErr := file.Stat()
		if statErr != nil {
			return statErr
		}
		payload, readErr := os.ReadFile(file.Name())
		if readErr != nil {
			return readErr
		}
		if !syncedPrefix && len(keptPrefix) > 0 && info.Size() > int64(len(keptPrefix)) && bytes.HasPrefix(payload, keptPrefix) && !bytes.Contains(payload, []byte(" power 500\n")) {
			syncedPrefix = true
		}
		return previousSync(file)
	}
	truncateRestoredConfiguration = func(file *os.File, size int64) error {
		truncateCalls++
		if !syncedPrefix || size != int64(len(keptPrefix)) {
			t.Fatalf("truncate to %d before the kept prefix was synced (prefix %d, synced %v)", size, len(keptPrefix), syncedPrefix)
		}
		return previousTruncate(file, size)
	}
	t.Cleanup(func() {
		syncExactRestoredConfiguration = previousSync
		truncateRestoredConfiguration = previousTruncate
	})
	installTornRestoreFault(t, tornRestoreFault{
		sequential: func(file *os.File, payload []byte) (int, error) {
			if len(payload) < 2 || payload[len(payload)-1] != '\n' {
				t.Fatalf("rollback payload = %q", payload)
			}
			durable, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return 0, readErr
			}
			n, writeErr := file.Write(payload[:len(payload)-1])
			if writeErr != nil {
				return n, writeErr
			}
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return n, readErr
			}
			kept := intactConfiguration(image, payload)
			if !bytes.HasPrefix(image, kept) || !bytes.Contains(kept, []byte(" power 900\n")) || bytes.Contains(kept, []byte(" power 500\n")) {
				t.Fatalf("kept prefix = %q, image %q", kept, image)
			}
			if len(kept) > len(durable) || !bytes.Contains(durable[:len(kept)], []byte(" power 500\n")) || bytes.Contains(durable[:len(kept)], []byte(" power 900\n")) {
				t.Fatalf("shorter original = %q, want only the 500 W binding", durable[:len(kept)])
			}
			keptPrefix = append([]byte(nil), kept...)
			return n, errors.New("stopped before the final newline")
		},
	})
	decision, err := bindingA.WriteFailsafePower(later(at, 3*time.Second), 500)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("same-width insertion err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("inserted binding was acknowledged after the prefix was left unsynced")
	}
	if truncateCalls < 1 || !syncedPrefix {
		t.Fatalf("truncate calls = %d, kept prefix synced %v", truncateCalls, syncedPrefix)
	}
	requireEqual(t, "live watts", bindingB.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatalf("shared store err = %v, payload %q", readErr, payload)
	}
	if !bytes.Equal(payload, keptPrefix) || bytes.Contains(payload, []byte(" power 500\n")) {
		t.Fatalf("recovered configuration = %q, kept %q", payload, keptPrefix)
	}
	reloaded, err := Open(directory, "resource.synthetic.bbb", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open acknowledged binding err = %v, payload %q", err, payload)
	}
	requireEqual(t, "acknowledged watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "acknowledged power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "acknowledged obligation", reloaded.Obligation().Watts, int64(900))
	inserted, err := Open(directory, "resource.synthetic.aaa", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(400),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open inserted binding err = %v, payload %q", err, payload)
	}
	requireEqual(t, "inserted watts", inserted.Failsafe().Watts, int64(400))
	requireEqual(t, "inserted power origin", inserted.Failsafe().PowerOrigin, OriginDeclared)
	if inserted.Failsafe().Watts == 500 {
		t.Fatalf("open returned the unacknowledged 500 W binding from %q", payload)
	}
}
