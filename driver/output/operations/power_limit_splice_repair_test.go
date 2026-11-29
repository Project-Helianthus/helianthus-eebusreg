package operations

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPowerLimitLeadingSpliceBlankFailureKeepsProduction(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service, otherService := acknowledgeConsumptionAndProduction(t, directory, at, "resource.synthetic.first")
	sawSplice := false
	installTornRestoreFault(t, tornRestoreFault{
		restore: writeOneDifferingByte,
		kept: func(file *os.File, payload []byte) (int, error) {
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				t.Fatal(readErr)
			}
			if stringsContainsPower(image, "9100") {
				sawSplice = true
			}
			if stringsContainsPower(payload, "9100") || bytes.HasPrefix(image, payload) || !bytes.Contains(payload, []byte(" 700\n")) {
				t.Fatalf("cleanup payload = %q, image %q", payload, image)
			}
			return 0, errors.New("cleanup write failed")
		},
	})
	previousPublication := republishKeptConfiguration
	republishKeptConfiguration = func(string, string, []byte, bool) error {
		return errors.New("publication failed")
	}
	t.Cleanup(func() { republishKeptConfiguration = previousPublication })
	previousBlank := writeBlankedConfiguration
	writeBlankedConfiguration = func(file *os.File, payload []byte) (int, error) {
		image, readErr := os.ReadFile(file.Name())
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !stringsContainsPower(image, "9100") || stringsContainsPower(payload, "9100") {
			t.Fatalf("blank image %q payload %q", image, payload)
		}
		return 0, errors.New("blank write failed")
	}
	t.Cleanup(func() { writeBlankedConfiguration = previousBlank })
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("blank failure err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after every cleanup write failed")
	}
	if !sawSplice {
		t.Fatal("cleanup never saw the spliced power")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	requireEqual(t, "live production watts", otherService.Failsafe().Watts, int64(700))
	stored, statErr := os.ReadFile(filepath.Join(directory, configurationFileName))
	if statErr != nil {
		t.Fatalf("shared store err = %v", statErr)
	}
	if stringsContainsPower(stored, "9100") || stringsContainsPower(stored, "1100") || !bytes.Contains(stored, []byte(" 700\n")) {
		t.Fatalf("blank failure published %q", stored)
	}
	reloaded, err := Open(directory, "resource.synthetic.first", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open torn binding err = %v", err)
	}
	if reloaded.Failsafe().Watts == 9100 {
		t.Fatal("open returned 9100 W after the splice could not be blanked")
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(815))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, failsafeDurationMinimum)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginRangeMinimum)
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open production err = %v", err)
	}
	if other.Failsafe().Watts == 9100 {
		t.Fatal("open returned 9100 W for the other binding")
	}
	requireEqual(t, "production watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "production duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "production power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "production duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "production obligation", other.Obligation().Watts, int64(700))
}

func TestPowerLimitLeadingSpaceRollbackKeepsTheProductionHeader(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service, _ := acknowledgeConsumptionAndProduction(t, directory, at, "resource.synthetic.first")
	path := filepath.Join(directory, configurationFileName)
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(payload) == 0 || payload[0] == ' ' {
		t.Fatalf("acknowledged image = %q", payload)
	}
	spaced := append([]byte{' '}, payload...)
	if err := os.WriteFile(path, spaced, 0o600); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open spaced header err = %v", err)
	}
	requireEqual(t, "spaced watts", opened.Failsafe().Watts, int64(700))
	requireEqual(t, "spaced duration", opened.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "spaced power origin", opened.Failsafe().PowerOrigin, OriginEnergyGuard)
	copiedSpace := false
	installTornRestoreFault(t, tornRestoreFault{
		restore: func(file *os.File, previous []byte) (int, error) {
			if len(previous) < 1 || previous[0] != ' ' {
				t.Fatalf("rollback payload = %q", previous)
			}
			published, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return 0, readErr
			}
			if len(published) < 1 || published[0] != configurationHeader[0] {
				t.Fatalf("published image = %q", published)
			}
			n, writeErr := file.WriteAt(previous[:1], 0)
			if writeErr != nil {
				return n, writeErr
			}
			if n != 1 {
				t.Fatalf("rollback wrote %d bytes", n)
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
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("leading space rollback err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the header was damaged")
	}
	if !copiedSpace {
		t.Fatal("rollback did not copy the leading space")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	repaired, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("shared store err = %v, payload %q", readErr, repaired)
	}
	if !bytes.HasPrefix(repaired, []byte(configurationHeader+"\n")) {
		t.Fatalf("salvage published records without a header: %q", repaired)
	}
	if stringsContainsPower(repaired, "1100") || stringsContainsPower(repaired, "9100") || !bytes.Contains(repaired, []byte(" 700\n")) {
		t.Fatalf("salvaged configuration = %q", repaired)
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
	reloaded, err := Open(directory, "resource.synthetic.first", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open consumption err = %v, payload %q", err, repaired)
	}
	if reloaded.Failsafe().Watts == 1100 || reloaded.Failsafe().Watts == 9100 {
		t.Fatalf("open returned %d W from %q", reloaded.Failsafe().Watts, repaired)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(815))
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
}

func TestPowerLimitLeadingSpliceRepublicationSyncsTheParentDirectory(t *testing.T) {
	t.Run("parent directory is synced after the rename", func(t *testing.T) {
		assertLeadingSpliceDirectorySync(t, true)
	})
	t.Run("unsynced rename blanks the spliced file", func(t *testing.T) {
		assertLeadingSpliceDirectorySync(t, false)
	})
}

func assertLeadingSpliceDirectorySync(t *testing.T, commitDirectory bool) {
	t.Helper()
	directory := t.TempDir()
	at := baseTime()
	service, _ := acknowledgeConsumptionAndProduction(t, directory, at, "resource.synthetic.first")
	syncs := 0
	var synced []byte
	blankCalls := 0
	if !commitDirectory {
		previousBlank := writeBlankedConfiguration
		writeBlankedConfiguration = func(file *os.File, payload []byte) (int, error) {
			blankCalls++
			if stringsContainsPower(payload, "9100") || !bytes.Contains(payload, []byte(" 700\n")) || !bytes.HasPrefix(payload, []byte(configurationHeader+"\n")) {
				t.Fatalf("blank payload = %q", payload)
			}
			return previousBlank(file, payload)
		}
		t.Cleanup(func() { writeBlankedConfiguration = previousBlank })
	}
	installTornRestoreFault(t, tornRestoreFault{
		restore: writeOneDifferingByte,
		kept: func(file *os.File, payload []byte) (int, error) {
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !stringsContainsPower(image, "9100") || bytes.HasPrefix(image, payload) {
				t.Fatalf("cleanup image %q payload %q", image, payload)
			}
			return 0, errors.New("cleanup write failed")
		},
		sync: func(file *os.File) error {
			syncs++
			if syncs == 1 {
				return errors.New("directory sync failed")
			}
			payload, readErr := os.ReadFile(filepath.Join(directory, configurationFileName))
			if readErr != nil {
				return readErr
			}
			synced = append([]byte(nil), payload...)
			if !commitDirectory {
				return errors.New("directory sync failed")
			}
			return file.Sync()
		},
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("republication err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the leading splice")
	}
	if commitDirectory {
		if syncs < 2 || stringsContainsPower(synced, "9100") || !bytes.Contains(synced, []byte(" 700\n")) {
			t.Fatalf("directory syncs = %d, synced image %q", syncs, synced)
		}
	} else if blankCalls < 1 {
		t.Fatalf("blank calls = %d, directory syncs = %d", blankCalls, syncs)
	}
	payload, readErr := os.ReadFile(filepath.Join(directory, configurationFileName))
	if readErr != nil {
		t.Fatalf("shared store err = %v, payload %q", readErr, payload)
	}
	if stringsContainsPower(payload, "9100") || stringsContainsPower(payload, "1100") || !bytes.Contains(payload, []byte(" 700\n")) {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	reloaded, err := Open(directory, "resource.synthetic.first", UseCaseConsumption, Source{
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

func acknowledgeConsumptionAndProduction(t *testing.T, directory string, at time.Time, consumptionResource string) (*Service, *Service) {
	t.Helper()
	service := openDeclared(t, directory, consumptionResource, UseCaseConsumption, 815, "synthetic-evse", at)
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
	if !found || !bytes.HasPrefix(firstRecord, []byte(consumptionResource+" ")) {
		t.Fatalf("affected binding does not sort first: %q", firstRecord)
	}
	return service, otherService
}
