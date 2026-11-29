package operations

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"
)

func acknowledgeFailsafe(t *testing.T, service *Service, at time.Time, watts int64, duration time.Duration) {
	t.Helper()
	written, err := service.WriteFailsafePower(later(at, 2*time.Second), watts)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "power reply", written.Reply, ReplyACK)
	written, err = service.WriteFailsafeDuration(later(at, 2*time.Second), duration)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "duration reply", written.Reply, ReplyACK)
}

func acknowledgedPowerStop(payload []byte, includeNewline bool) (int, error) {
	if !bytes.HasPrefix(payload, []byte(configurationHeader+"\n")) {
		return 0, errors.New("missing configuration header")
	}
	rest := payload[len(configurationHeader)+1:]
	line, _, found := bytes.Cut(rest, []byte{'\n'})
	if !found || len(line) == 0 {
		return 0, errors.New("missing power line")
	}
	stop := len(configurationHeader) + 1 + len(line)
	if includeNewline {
		stop++
	}
	if stop <= 0 || stop > len(payload) {
		return 0, errors.New("power line exceeds the acknowledged image")
	}
	return stop, nil
}

func stopAfterAcknowledgedPower(t *testing.T, includeNewline bool, stalled *[]byte) func(*os.File, []byte) (int, error) {
	t.Helper()
	calls := 0
	return func(file *os.File, payload []byte) (int, error) {
		calls++
		if calls > 1 {
			return 0, errors.New("later write failed")
		}
		stop, err := acknowledgedPowerStop(payload, includeNewline)
		if err != nil {
			return 0, err
		}
		n, writeErr := file.Write(payload[:stop])
		if writeErr != nil {
			return n, writeErr
		}
		image, readErr := os.ReadFile(file.Name())
		if readErr != nil {
			return n, readErr
		}
		*stalled = append([]byte(nil), image...)
		return n, errors.New("stopped during salvage")
	}
}

func TestPowerLimitSameWidthInsertionDoesNotPublishDuplicatePower(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	bindingB := openDeclared(t, directory, "resource.synthetic.bbb", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, bindingB, later(at, time.Second))
	acknowledgeFailsafe(t, bindingB, at, 900, 3*time.Hour)
	acknowledged, err := os.ReadFile(directory + "/power-limit-configuration")
	if err != nil {
		t.Fatal(err)
	}
	bindingA := openDeclared(t, directory, "resource.synthetic.aaa", UseCaseConsumption, 400, "synthetic-evse", at)
	sendHeartbeat(t, bindingA, later(at, time.Second))
	var stalled []byte
	installTornRestoreFault(t, tornRestoreFault{
		sequential: stopAfterAcknowledgedPower(t, true, &stalled),
	})
	decision, err := bindingA.WriteFailsafePower(later(at, 3*time.Second), 500)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("same-width insertion err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("inserted binding was acknowledged after the copy stopped")
	}
	powerLine := []byte("resource.synthetic.bbb consumption power 900\n")
	if bytes.Count(stalled, powerLine) != 2 {
		t.Fatalf("stalled image = %q, want the acknowledged power line twice", stalled)
	}
	requireEqual(t, "live watts", bindingB.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Count(payload, powerLine) != 1 || bytes.Contains(payload, []byte(" 500\n")) {
		t.Fatalf("recovered configuration = %q", payload)
	}
	reloaded, err := Open(directory, "resource.synthetic.bbb", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open acknowledged binding err = %v, payload %q", err, payload)
	}
	requireEqual(t, "acknowledged watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "acknowledged duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "acknowledged power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "acknowledged duration origin", reloaded.Failsafe().DurationOrigin, OriginEnergyGuard)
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
	if !bytes.Equal(payload, acknowledged) {
		t.Fatalf("recovered configuration = %q, acknowledged %q", payload, acknowledged)
	}
}

func TestPowerLimitShiftedInsertionKeepsAcknowledgedRecords(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeFailsafe(t, otherService, at, 700, 4*time.Hour)
	acknowledged, err := os.ReadFile(directory + "/power-limit-configuration")
	if err != nil {
		t.Fatal(err)
	}
	first := openDeclared(t, directory, "resource.synthetic.first", UseCaseConsumption, 400, "synthetic-evse", at)
	sendHeartbeat(t, first, later(at, time.Second))
	previousSync := syncExactRestoredConfiguration
	var views []exactSyncView
	syncExactRestoredConfiguration = func(file *os.File) error {
		info, statErr := file.Stat()
		if statErr != nil {
			return statErr
		}
		payload, readErr := os.ReadFile(file.Name())
		if readErr != nil {
			return readErr
		}
		views = append(views, exactSyncView{size: info.Size(), payload: append([]byte(nil), payload...)})
		return previousSync(file)
	}
	t.Cleanup(func() { syncExactRestoredConfiguration = previousSync })
	var stalled []byte
	installTornRestoreFault(t, tornRestoreFault{
		sequential: stopAfterAcknowledgedPower(t, false, &stalled),
	})
	decision, err := first.WriteFailsafePower(later(at, 3*time.Second), 500)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("shifted insertion err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("inserted binding was acknowledged after the copy stopped")
	}
	if !bytes.Contains(stalled, []byte("power 7000\n")) || !bytes.Contains(stalled, []byte("power 700\n")) {
		t.Fatalf("stalled image = %q, want the impostor power and the acknowledged power", stalled)
	}
	requireEqual(t, "live watts", otherService.Failsafe().Watts, int64(700))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(payload, []byte(" 500\n")) || bytes.Contains(payload, []byte("7000")) {
		t.Fatalf("unacknowledged power published: %q", payload)
	}
	if !bytes.Equal(payload, acknowledged) {
		t.Fatalf("recovered configuration = %q, acknowledged %q", payload, acknowledged)
	}
	if len(views) != 2 {
		t.Fatalf("salvage syncs = %d, want the kept bytes and then the shortened file", len(views))
	}
	if views[0].size <= int64(len(payload)) || !bytes.HasPrefix(views[0].payload, payload) {
		t.Fatalf("first sync size %d payload %q, want the longer file with the kept bytes", views[0].size, views[0].payload)
	}
	if views[1].size != int64(len(payload)) || !bytes.Equal(views[1].payload, payload) {
		t.Fatalf("second sync size %d payload %q, want the shortened configuration", views[1].size, views[1].payload)
	}
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open shifted binding err = %v, payload %q", err, payload)
	}
	requireEqual(t, "shifted watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "shifted duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "shifted power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "shifted duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "shifted obligation", other.Obligation().Watts, int64(700))
	inserted, err := Open(directory, "resource.synthetic.first", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(400),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open inserted binding err = %v, payload %q", err, payload)
	}
	requireEqual(t, "inserted watts", inserted.Failsafe().Watts, int64(400))
	requireEqual(t, "inserted power origin", inserted.Failsafe().PowerOrigin, OriginDeclared)
}

func TestPowerLimitLeadingSpliceCleanupFailureDoesNotOpenSplicedPower(t *testing.T) {
	t.Run("intact lines are published again", func(t *testing.T) {
		assertLeadingSpliceCleanup(t, false)
	})
	t.Run("publication failure keeps the intact binding", func(t *testing.T) {
		assertLeadingSpliceCleanup(t, true)
	})
}

func assertLeadingSpliceCleanup(t *testing.T, failPublication bool) {
	t.Helper()
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.first", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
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
	if !found || !bytes.HasPrefix(firstRecord, []byte("resource.synthetic.first ")) {
		t.Fatalf("affected binding does not sort first: %q", firstRecord)
	}
	cleanupWrites := 0
	sawSplice := false
	installTornRestoreFault(t, tornRestoreFault{
		restore: writeOneDifferingByte,
		kept: func(file *os.File, payload []byte) (int, error) {
			cleanupWrites++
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
	if failPublication {
		previous := republishKeptConfiguration
		republishKeptConfiguration = func(string, string, []byte, bool) error {
			return errors.New("publication failed")
		}
		t.Cleanup(func() { republishKeptConfiguration = previous })
	}
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("leading splice err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the cleanup write failed")
	}
	if cleanupWrites < 1 || !sawSplice {
		t.Fatalf("cleanup writes = %d, spliced image seen %v", cleanupWrites, sawSplice)
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatalf("shared store after cleanup err = %v, payload %q", readErr, payload)
	}
	if stringsContainsPower(payload, "9100") || stringsContainsPower(payload, "1100") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	if !bytes.Contains(payload, []byte(" 700\n")) {
		t.Fatalf("intact production record missing: %q", payload)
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
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, failsafeDurationMinimum)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginRangeMinimum)
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open other binding err = %v, payload %q", err, payload)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
}

func stringsContainsPower(payload []byte, watts string) bool {
	return bytes.Contains(payload, []byte(" "+watts+"\n")) || bytes.Contains(payload, []byte(" "+watts))
}

func TestPowerLimitFinalRecordWithoutNewlineStaysAcknowledged(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.first", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeFailsafe(t, service, at, 900, 3*time.Hour)
	acknowledgeFailsafe(t, otherService, at, 700, 4*time.Hour)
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
	installTornRestoreFault(t, tornRestoreFault{restore: writeOneDifferingByte})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("torn write err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the final record tore")
	}
	requireEqual(t, "live watts", otherService.Failsafe().Watts, int64(700))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if stringsContainsPower(payload, "9100") || stringsContainsPower(payload, "1100") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open final record err = %v, payload %q", err, payload)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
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
}
