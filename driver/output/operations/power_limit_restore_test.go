package operations

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPowerLimitInterruptedRestoreDoesNotClearEveryBinding(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	first := openDeclared(t, directory, "resource.synthetic.one", UseCaseConsumption, 815, "synthetic-evse", at)
	second := openDeclared(t, directory, "resource.synthetic.two", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, first, later(at, time.Second))
	sendHeartbeat(t, second, later(at, time.Second))
	written, err := first.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "first reply", written.Reply, ReplyACK)
	written, err = second.WriteFailsafePower(later(at, 2*time.Second), 700)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "second reply", written.Reply, ReplyACK)
	written, err = first.WriteFailsafeDuration(later(at, 2*time.Second), 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "first duration", written.Reply, ReplyACK)
	written, err = second.WriteFailsafeDuration(later(at, 2*time.Second), 4*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "second duration", written.Reply, ReplyACK)
	acknowledged, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	previousSync := syncDirectory
	previousRestore := restorePublishedConfiguration
	previousWrite := writeRestoredConfiguration
	syncDirectory = func(*os.File) error {
		return errors.New("directory sync failed")
	}
	restorePublishedConfiguration = func(string, string, []byte, bool) error {
		return errors.New("rollback failed")
	}
	writeRestoredConfiguration = func(*os.File, []byte) (int, error) {
		return 0, errors.New("interrupted while restoring")
	}
	t.Cleanup(func() {
		syncDirectory = previousSync
		restorePublishedConfiguration = previousRestore
		writeRestoredConfiguration = previousWrite
	})
	decision, err := first.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("interrupted restore err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the restore was interrupted")
	}
	requireEqual(t, "live watts", first.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.TrimSpace(string(payload)) == "" {
		t.Fatal("interrupted restore left the shared configuration empty")
	}
	if !bytes.Equal(payload, acknowledged) {
		t.Fatalf("restored configuration = %q, acknowledged %q", payload, acknowledged)
	}
	if strings.Contains(string(payload), " 1100\n") {
		t.Fatalf("unacknowledged power left for the next open: %q", payload)
	}
	if !strings.Contains(string(payload), " 700\n") {
		t.Fatalf("other binding missing after interrupted restore: %q", payload)
	}
	reloaded, err := Open(directory, "resource.synthetic.one", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded obligation", reloaded.Obligation().Watts, int64(900))
	other, err := Open(directory, "resource.synthetic.two", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
}

func TestPowerLimitTornRestoreRewriteFailureDoesNotPublishSplicedFailsafe(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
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
	previousSync := syncDirectory
	previousRestore := restorePublishedConfiguration
	previousWrite := writeRestoredConfiguration
	previousCommit := commitRestoredConfiguration
	previousFinish := finishRestoredConfiguration
	var finalWrite int
	syncDirectory = func(*os.File) error {
		return errors.New("directory sync failed")
	}
	restorePublishedConfiguration = func(string, string, []byte, bool) error {
		return errors.New("rollback failed")
	}
	writeRestoredConfiguration = func(file *os.File, payload []byte) (int, error) {
		return writeSplicedFailsafePrefix(directory, file, payload)
	}
	commitRestoredConfiguration = func(*os.File, []byte) (int, error) {
		return 0, errors.New("rewrite failed")
	}
	finishRestoredConfiguration = func(file *os.File, payload []byte, offset int64) (int, error) {
		if offset == 0 {
			n, err := writeSplicedFailsafePrefix(directory, file, payload)
			finalWrite = n
			return n, err
		}
		return file.WriteAt(payload, offset)
	}
	t.Cleanup(func() {
		syncDirectory = previousSync
		restorePublishedConfiguration = previousRestore
		writeRestoredConfiguration = previousWrite
		commitRestoredConfiguration = previousCommit
		finishRestoredConfiguration = previousFinish
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("torn restore err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the rewrite failed")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	if finalWrite <= 0 || finalWrite >= len(acknowledged) {
		t.Fatalf("final write did not stop after the first differing digit: wrote %d of %d", finalWrite, len(acknowledged))
	}
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(payload), " 9100") || strings.Contains(string(payload), " 1100\n") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	if !bytes.Equal(payload, acknowledged) {
		t.Fatalf("restored configuration = %q, acknowledged %q", payload, acknowledged)
	}
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginEnergyGuard)
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
}
