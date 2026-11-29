package operations

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPowerLimitCleanupSyncFailureDoesNotOpenSplicedPower(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeFailsafe(t, service, at, 900, 3*time.Hour)
	acknowledgeFailsafe(t, otherService, at, 700, 4*time.Hour)
	acknowledged, err := os.ReadFile(filepath.Join(directory, configurationFileName))
	if err != nil {
		t.Fatal(err)
	}
	_, afterHeader, found := bytes.Cut(acknowledged, []byte{'\n'})
	firstRecord, _, _ := bytes.Cut(afterHeader, []byte{'\n'})
	if !found || bytes.HasPrefix(firstRecord, []byte("resource.synthetic.unit ")) {
		t.Fatalf("affected binding does not sort last: %q", firstRecord)
	}
	syncs := 0
	sawSplice := false
	previousSync := syncExactRestoredConfiguration
	syncExactRestoredConfiguration = func(file *os.File) error {
		syncs++
		image, readErr := os.ReadFile(file.Name())
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(image, []byte(" 9100")) {
			sawSplice = true
		}
		return errors.New("cleanup sync failed")
	}
	t.Cleanup(func() { syncExactRestoredConfiguration = previousSync })
	installTornRestoreFault(t, tornRestoreFault{restore: writeOneDifferingByte})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("cleanup sync err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the cleanup sync failed")
	}
	if syncs < 1 || !sawSplice {
		t.Fatalf("cleanup syncs = %d, spliced image seen %v", syncs, sawSplice)
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(filepath.Join(directory, configurationFileName))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if stringsContainsPower(payload, "9100") || stringsContainsPower(payload, "1100") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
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
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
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
}

func TestPowerLimitDamagedHeaderBlankKeepsProduction(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service, _ := acknowledgeConsumptionAndProduction(t, directory, at, "resource.synthetic.first")
	path := filepath.Join(directory, configurationFileName)
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte{' '}, payload...), 0o600); err != nil {
		t.Fatal(err)
	}
	copiedSpace := false
	installTornRestoreFault(t, tornRestoreFault{
		restore: func(file *os.File, previous []byte) (int, error) {
			if len(previous) < 1 || previous[0] != ' ' {
				t.Fatalf("rollback payload = %q", previous)
			}
			n, writeErr := file.WriteAt(previous[:1], 0)
			if writeErr != nil {
				return n, writeErr
			}
			damaged, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return n, readErr
			}
			if len(damaged) < 2 || damaged[0] != ' ' || damaged[1] != configurationHeader[1] {
				t.Fatalf("damaged header = %q", damaged)
			}
			copiedSpace = true
			return n, errors.New("copied only the leading space")
		},
		kept: func(*os.File, []byte) (int, error) {
			return 0, errors.New("cleanup write failed")
		},
	})
	previousPublication := republishKeptConfiguration
	republishKeptConfiguration = func(string, string, []byte, bool) error {
		return errors.New("publication failed")
	}
	t.Cleanup(func() { republishKeptConfiguration = previousPublication })
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("damaged header err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the header was damaged")
	}
	if !copiedSpace {
		t.Fatal("rollback did not copy the leading space")
	}
	repaired, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("shared store err = %v, payload %q", readErr, repaired)
	}
	if !bytes.HasPrefix(repaired, []byte(configurationHeader+"\n")) || stringsContainsPower(repaired, "1100") || stringsContainsPower(repaired, "9100") {
		t.Fatalf("unrepaired configuration = %q", repaired)
	}
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open production err = %v, payload %q", err, repaired)
	}
	requireEqual(t, "production watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "production duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "production power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "production duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "production obligation", other.Obligation().Watts, int64(700))
}

func TestPowerLimitStaleDurationSuffixKeepsProductionDuration(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service, otherService := acknowledgeConsumptionAndProduction(t, directory, at, "resource.synthetic.first")
	durationLine := []byte(fmt.Sprintf("resource.synthetic.other production duration %d", (4 * time.Hour).Nanoseconds()))
	extended := []byte(fmt.Sprintf("duration %d", (400 * time.Hour).Nanoseconds()))
	var stalled []byte
	installTornRestoreFault(t, tornRestoreFault{
		sequential: func(file *os.File, payload []byte) (int, error) {
			if len(payload) < 2 || payload[len(payload)-1] != '\n' || !bytes.Contains(payload, durationLine) {
				t.Fatalf("rollback payload = %q", payload)
			}
			n, writeErr := file.Write(payload[:len(payload)-1])
			if writeErr != nil {
				return n, writeErr
			}
			if n != len(payload)-1 {
				t.Fatalf("rollback wrote %d, want %d", n, len(payload)-1)
			}
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return n, readErr
			}
			stalled = append([]byte(nil), image...)
			return n, errors.New("stopped before the final newline")
		},
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 11000)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("stale suffix err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the duration suffix was left")
	}
	if !bytes.Contains(stalled, extended) {
		t.Fatalf("rollback did not leave the extended duration token in %q", stalled)
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	requireEqual(t, "live production watts", otherService.Failsafe().Watts, int64(700))
	payload, readErr := os.ReadFile(filepath.Join(directory, configurationFileName))
	if readErr != nil {
		t.Fatalf("shared store err = %v, payload %q", readErr, payload)
	}
	if bytes.Contains(payload, extended) || !bytes.Contains(payload, durationLine) || stringsContainsPower(payload, "11000") {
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
	if reloaded.Failsafe().Watts == 11000 {
		t.Fatalf("open returned 11000 W from %q", payload)
	}
	requireEqual(t, "consumption watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "consumption duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "consumption power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
}
