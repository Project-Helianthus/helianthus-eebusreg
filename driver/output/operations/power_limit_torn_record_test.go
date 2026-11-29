package operations

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type tornRestoreFault struct {
	restore    func(*os.File, []byte) (int, error)
	sequential func(*os.File, []byte) (int, error)
	kept       func(*os.File, []byte) (int, error)
	sync       func(*os.File) error
}

func installTornRestoreFault(t *testing.T, fault tornRestoreFault) {
	t.Helper()
	previousSync := syncDirectory
	previousRestore := restorePublishedConfiguration
	previousWrite := writeRestoredConfiguration
	previousCommit := commitRestoredConfiguration
	previousFinish := finishRestoredConfiguration
	previousDirect := directRestoredConfiguration
	previousExact := writeExactRestoredConfiguration
	previousSequential := writeSequentialRestoredConfiguration
	previousKept := writeKeptConfiguration
	syncDirectory = func(file *os.File) error {
		if fault.sync != nil {
			return fault.sync(file)
		}
		return errors.New("directory sync failed")
	}
	restorePublishedConfiguration = func(string, string, []byte, bool) error {
		return errors.New("rollback failed")
	}
	writeRestoredConfiguration = func(file *os.File, payload []byte) (int, error) {
		if fault.restore != nil {
			return fault.restore(file, payload)
		}
		return 0, errors.New("restore write failed")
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
		if fault.sequential != nil {
			return fault.sequential(file, payload)
		}
		return 0, errors.New("later write failed")
	}
	writeKeptConfiguration = func(file *os.File, payload []byte) (int, error) {
		if fault.kept != nil {
			return fault.kept(file, payload)
		}
		return previousKept(file, payload)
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
		writeKeptConfiguration = previousKept
	})
}

func TestPowerLimitFailedCleanupWriteDropsSplicedTail(t *testing.T) {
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
	_, afterHeader, found := bytes.Cut(acknowledged, []byte{'\n'})
	firstRecord, _, _ := bytes.Cut(afterHeader, []byte{'\n'})
	if !found || bytes.HasPrefix(firstRecord, []byte("resource.synthetic.unit ")) {
		t.Fatalf("affected binding does not sort last: %q", firstRecord)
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
			if strings.Contains(string(image), " 9100") {
				sawSplice = true
			}
			if strings.Contains(string(payload), " 9100") || !bytes.HasPrefix(image, payload) || !bytes.Contains(payload, []byte(" 700\n")) {
				t.Fatalf("cleanup payload = %q, image %q", payload, image)
			}
			return 0, errors.New("cleanup write failed")
		},
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("cleanup write err = %v", err)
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
		t.Fatal(readErr)
	}
	if strings.Contains(string(payload), " 9100") || strings.Contains(string(payload), " 1100\n") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open after failed cleanup err = %v, payload %q", err, payload)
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
		t.Fatalf("open other after failed cleanup err = %v, payload %q", err, payload)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
}

func TestPowerLimitInsertedRecordDoesNotDropAcknowledgedPower(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	bindingB := openDeclared(t, directory, "resource.synthetic.bbb", UseCaseConsumption, 815, "synthetic-evse", at)
	bindingC := openDeclared(t, directory, "resource.synthetic.ccc", UseCaseProduction, 640, "synthetic-inverter", at)
	bindingA := openDeclared(t, directory, "resource.synthetic.aaa", UseCaseConsumption, 400, "synthetic-evse", at)
	sendHeartbeat(t, bindingB, later(at, time.Second))
	sendHeartbeat(t, bindingC, later(at, time.Second))
	sendHeartbeat(t, bindingA, later(at, time.Second))
	written, err := bindingB.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "binding b reply", written.Reply, ReplyACK)
	written, err = bindingB.WriteFailsafeDuration(later(at, 2*time.Second), 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "binding b duration", written.Reply, ReplyACK)
	written, err = bindingC.WriteFailsafePower(later(at, 2*time.Second), 700)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "binding c reply", written.Reply, ReplyACK)
	written, err = bindingC.WriteFailsafeDuration(later(at, 2*time.Second), 4*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "binding c duration", written.Reply, ReplyACK)
	acknowledged, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	var stalled []byte
	sequentialBytes := 0
	installTornRestoreFault(t, tornRestoreFault{
		sequential: func(file *os.File, payload []byte) (int, error) {
			if stalled == nil {
				stalled, readErr = os.ReadFile(file.Name())
				if readErr != nil {
					return 0, readErr
				}
				if len(payload) < 1 {
					return 0, errors.New("empty sequential payload")
				}
				n, writeErr := file.Write(payload[:1])
				sequentialBytes += n
				if writeErr != nil {
					return n, writeErr
				}
				return n, errors.New("stopped in the header")
			}
			return 0, errors.New("later write failed")
		},
	})
	decision, err := bindingA.WriteFailsafePower(later(at, 3*time.Second), 500)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("inserted binding err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("inserted binding was acknowledged after the rollback stalled")
	}
	if sequentialBytes < 1 || sequentialBytes >= len(configurationHeader) {
		t.Fatalf("sequential bytes = %d, header length %d", sequentialBytes, len(configurationHeader))
	}
	if !bytes.HasPrefix(stalled, []byte(configurationHeader+"\n")) || !bytes.Contains(stalled, []byte("resource.synthetic.aaa ")) || !bytes.Contains(stalled, []byte(" 900\n")) {
		t.Fatalf("rollback stalled outside the inserted image %q", stalled)
	}
	requireEqual(t, "live binding b watts", bindingB.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(payload, acknowledged) {
		t.Fatalf("recovered configuration = %q, acknowledged %q", payload, acknowledged)
	}
	if strings.Contains(string(payload), " 500\n") {
		t.Fatalf("unacknowledged inserted power published: %q", payload)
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
	other, err := Open(directory, "resource.synthetic.ccc", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open following binding err = %v, payload %q", err, payload)
	}
	requireEqual(t, "following watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "following duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "following power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	inserted, err := Open(directory, "resource.synthetic.aaa", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(400),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open inserted binding err = %v, payload %q", err, payload)
	}
	requireEqual(t, "inserted watts", inserted.Failsafe().Watts, int64(400))
	requireEqual(t, "inserted power origin", inserted.Failsafe().PowerOrigin, OriginDeclared)
}

func TestPowerLimitSoleTornRecordOpensFromDeclaredFallback(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, service, later(at, time.Second))
	written, err := service.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reply", written.Reply, ReplyACK)
	written, err = service.WriteFailsafeDuration(later(at, 2*time.Second), 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "duration", written.Reply, ReplyACK)
	sawSplice := false
	installTornRestoreFault(t, tornRestoreFault{
		restore: writeOneDifferingByte,
		sequential: func(file *os.File, payload []byte) (int, error) {
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return 0, readErr
			}
			if strings.Contains(string(image), " 9100") {
				sawSplice = true
			}
			return 0, errors.New("later write failed")
		},
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("sole torn record err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the sole record tore")
	}
	if !sawSplice {
		t.Fatal("sole record never showed the spliced power")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	_, statErr := os.Stat(directory + "/power-limit-configuration")
	if !errors.Is(statErr, os.ErrNotExist) {
		payload, _ := os.ReadFile(directory + "/power-limit-configuration")
		t.Fatalf("sole torn record left %q, stat %v", payload, statErr)
	}
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open sole torn record err = %v", err)
	}
	if reloaded.Failsafe().Watts == 9100 {
		t.Fatal("open returned 9100 W from the sole torn record")
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(815))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, failsafeDurationMinimum)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginDeclared)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginRangeMinimum)
	requireEqual(t, "reloaded obligation", reloaded.Obligation().Watts, int64(815))
}

func TestPowerLimitFailedCleanupTruncationDoesNotOpenSplicedPower(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	acknowledgeFailsafe(t, service, at, 900, 3*time.Hour)
	acknowledgeFailsafe(t, otherService, at, 700, 4*time.Hour)
	acknowledged, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	_, afterHeader, found := bytes.Cut(acknowledged, []byte{'\n'})
	firstRecord, _, _ := bytes.Cut(afterHeader, []byte{'\n'})
	if !found || bytes.HasPrefix(firstRecord, []byte("resource.synthetic.unit ")) {
		t.Fatalf("affected binding does not sort last: %q", firstRecord)
	}
	installTornRestoreFault(t, tornRestoreFault{restore: writeOneDifferingByte})
	previousTruncate := truncateRestoredConfiguration
	truncateCalls := 0
	sawTrailingSplice := false
	truncateRestoredConfiguration = func(file *os.File, size int64) error {
		truncateCalls++
		image, err := os.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		power := bytes.Index(image, []byte(" 700\n"))
		splice := bytes.Index(image, []byte(" 9100"))
		if power >= 0 && splice > power && int64(len(image)) > size {
			sawTrailingSplice = true
		}
		return errors.New("truncate failed")
	}
	t.Cleanup(func() { truncateRestoredConfiguration = previousTruncate })
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("cleanup truncation err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after cleanup truncation failed")
	}
	if truncateCalls < 1 || !sawTrailingSplice {
		t.Fatalf("truncate calls = %d, trailing splice seen %v", truncateCalls, sawTrailingSplice)
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(payload), " 9100") || strings.Contains(string(payload), " 1100\n") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open after failed cleanup truncation err = %v, payload %q", err, payload)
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
		t.Fatalf("open other after failed cleanup truncation err = %v, payload %q", err, payload)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
}
