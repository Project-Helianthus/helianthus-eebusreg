package operations

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPowerLimitOneByteRestoreDoesNotOpenSplicedPower(t *testing.T) {
	t.Run("affected binding sorts last", func(t *testing.T) {
		restoreOneByteAndReopen(t, "resource.synthetic.unit", false)
	})
	t.Run("affected binding sorts first", func(t *testing.T) {
		restoreOneByteAndReopen(t, "resource.synthetic.first", true)
	})
}

func restoreOneByteAndReopen(t *testing.T, resource string, affectedFirst bool) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, resource, UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	written, err := service.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "first reply", written.Reply, ReplyACK)
	written, err = service.WriteFailsafeDuration(later(at, 2*time.Second), 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "first duration", written.Reply, ReplyACK)
	written, err = otherService.WriteFailsafePower(later(at, 2*time.Second), 700)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "other reply", written.Reply, ReplyACK)
	written, err = otherService.WriteFailsafeDuration(later(at, 2*time.Second), 4*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "other duration", written.Reply, ReplyACK)
	acknowledged, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	_, afterHeader, found := bytes.Cut(acknowledged, []byte{'\n'})
	firstRecord, _, _ := bytes.Cut(afterHeader, []byte{'\n'})
	if !found || bytes.HasPrefix(firstRecord, []byte(resource+" ")) != affectedFirst {
		t.Fatalf("first record %q, affected first %v", firstRecord, affectedFirst)
	}
	previousSync := syncDirectory
	previousRestore := restorePublishedConfiguration
	previousWrite := writeRestoredConfiguration
	previousCommit := commitRestoredConfiguration
	previousFinish := finishRestoredConfiguration
	previousDirect := directRestoredConfiguration
	previousExact := writeExactRestoredConfiguration
	previousSequential := writeSequentialRestoredConfiguration
	sequentialWrites := 0
	sawSplicedImage := false
	syncDirectory = func(*os.File) error {
		return errors.New("directory sync failed")
	}
	restorePublishedConfiguration = func(string, string, []byte, bool) error {
		return errors.New("rollback failed")
	}
	writeRestoredConfiguration = func(file *os.File, payload []byte) (int, error) {
		return writeOneDifferingByte(file, payload)
	}
	commitRestoredConfiguration = func(*os.File, []byte) (int, error) {
		return 0, errors.New("rewrite failed")
	}
	finishRestoredConfiguration = func(*os.File, []byte, int64) (int, error) {
		return 0, errors.New("continuation failed")
	}
	directRestoredConfiguration = func(*os.File, []byte, int64) (int, error) {
		return 0, errors.New("direct write failed")
	}
	writeExactRestoredConfiguration = func(*os.File, []byte) (int, error) {
		return 0, errors.New("exact write failed")
	}
	writeSequentialRestoredConfiguration = func(file *os.File, payload []byte) (int, error) {
		sequentialWrites++
		if sequentialWrites == 1 {
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return 0, readErr
			}
			if strings.Contains(string(image), " 9100") {
				sawSplicedImage = true
			}
			if len(payload) < 1 {
				return 0, errors.New("empty sequential payload")
			}
			n, writeErr := file.Write(payload[:1])
			if writeErr != nil {
				return n, writeErr
			}
			return n, errors.New("stopped after one byte")
		}
		return 0, errors.New("later write failed")
	}
	t.Cleanup(func() {
		syncDirectory = previousSync
		restorePublishedConfiguration = previousRestore
		writeRestoredConfiguration = previousWrite
		commitRestoredConfiguration = previousCommit
		finishRestoredConfiguration = previousFinish
		directRestoredConfiguration = previousDirect
		writeExactRestoredConfiguration = previousExact
		writeSequentialRestoredConfiguration = previousSequential
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("one-byte restore err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the one-byte restore")
	}
	if sequentialWrites < 1 || !sawSplicedImage {
		t.Fatalf("sequential writes = %d, spliced image seen %v", sequentialWrites, sawSplicedImage)
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	requireEqual(t, "live duration", service.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "live power origin", service.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "live duration origin", service.Failsafe().DurationOrigin, OriginEnergyGuard)
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(payload), " 9100") || strings.Contains(string(payload), " 1100\n") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	reloaded, err := Open(directory, resource, UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open after one-byte restore err = %v, payload %q", err, payload)
	}
	if reloaded.Failsafe().Watts == 9100 {
		t.Fatalf("open returned 9100 W from %q", payload)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(815))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, failsafeDurationMinimum)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginRangeMinimum)
	requireEqual(t, "reloaded obligation", reloaded.Obligation().Watts, int64(815))
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open other after one-byte restore err = %v, payload %q", err, payload)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
	if !bytes.Contains(payload, []byte(" 700\n")) || bytes.Contains(payload, acknowledged) {
		t.Fatalf("kept prefix = %q, acknowledged %q", payload, acknowledged)
	}
}

func writeOneDifferingByte(file *os.File, payload []byte) (int, error) {
	published, err := os.ReadFile(file.Name())
	if err != nil {
		return 0, err
	}
	offset := 0
	for offset < len(payload) && offset < len(published) && payload[offset] == published[offset] {
		offset++
	}
	if offset >= len(payload) || offset >= len(published) {
		return 0, errors.New("acknowledged image has no differing byte")
	}
	wrote, writeErr := file.WriteAt(payload[offset:offset+1], int64(offset))
	if writeErr != nil {
		return wrote, writeErr
	}
	if wrote != 1 {
		return wrote, errors.New("differing byte was not written")
	}
	return wrote, errors.New("stopped after one byte")
}
