package operations

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type shortRestoreFault struct {
	stallDirect    bool
	stallExact     bool
	failFirstExact bool
	exactWrites    *int
	onExactSync    func(*os.File)
}

func TestPowerLimitPersistentShortRestoreDoesNotLoadSplicedFailsafe(t *testing.T) {
	t.Run("direct write restores", func(t *testing.T) {
		persistentShortRestore(t, shortRestoreFault{})
	})
	t.Run("direct write stalls", func(t *testing.T) {
		persistentShortRestore(t, shortRestoreFault{stallDirect: true})
	})
	t.Run("both final rewrites write nothing", func(t *testing.T) {
		persistentShortRestore(t, shortRestoreFault{stallDirect: true, stallExact: true})
	})
}

func persistentShortRestore(t *testing.T, fault shortRestoreFault) []byte {
	t.Helper()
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
	previousDirect := directRestoredConfiguration
	previousExact := writeExactRestoredConfiguration
	previousExactSync := syncExactRestoredConfiguration
	directWrites := 0
	exactWrites := 0
	var exactImage []byte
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
		if fault.stallExact {
			return 0, errors.New("continuation stalled")
		}
		if offset != 0 {
			return 0, errors.New("short write persists")
		}
		return writeSplicedFailsafePrefix(directory, file, payload)
	}
	directRestoredConfiguration = func(file *os.File, payload []byte, offset int64) (int, error) {
		directWrites++
		if fault.stallDirect {
			return 0, errors.New("direct write stalled")
		}
		return previousDirect(file, payload, offset)
	}
	writeExactRestoredConfiguration = func(file *os.File, payload []byte) (int, error) {
		exactWrites++
		if exactWrites == 1 && (fault.stallExact || fault.failFirstExact) {
			image, readErr := os.ReadFile(file.Name())
			if readErr != nil {
				return 0, readErr
			}
			exactImage = append([]byte(nil), image...)
		}
		if fault.stallExact || (fault.failFirstExact && exactWrites == 1) {
			return 0, errors.New("exact write stalled")
		}
		return previousExact(file, payload)
	}
	syncExactRestoredConfiguration = func(file *os.File) error {
		if fault.onExactSync != nil {
			fault.onExactSync(file)
		}
		return previousExactSync(file)
	}
	t.Cleanup(func() {
		syncDirectory = previousSync
		restorePublishedConfiguration = previousRestore
		writeRestoredConfiguration = previousWrite
		commitRestoredConfiguration = previousCommit
		finishRestoredConfiguration = previousFinish
		directRestoredConfiguration = previousDirect
		writeExactRestoredConfiguration = previousExact
		syncExactRestoredConfiguration = previousExactSync
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("persistent short restore err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the short restore persisted")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	if directWrites == 0 {
		t.Fatal("short restore never reached the direct write")
	}
	if fault.exactWrites != nil {
		*fault.exactWrites = exactWrites
	}
	if fault.stallExact && exactWrites != 2 {
		t.Fatalf("final rewrites = %d, want both descriptors", exactWrites)
	}
	if fault.stallExact && !strings.Contains(string(exactImage), " 9100") {
		t.Fatalf("interrupted rollback left %q, want 9100", exactImage)
	}
	if fault.failFirstExact && exactWrites != 2 {
		t.Fatalf("final rewrites = %d, want the failed descriptor and its replacement", exactWrites)
	}
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(payload), " 9100") || strings.Contains(string(payload), " 9000") || strings.Contains(string(payload), " 1100\n") {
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
		t.Fatalf("open after persistent short restore err = %v", err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded obligation", reloaded.Obligation().Watts, int64(900))
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open other after persistent short restore err = %v", err)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
	return acknowledged
}

type exactSyncView struct {
	size    int64
	payload []byte
}

func TestPowerLimitExactRestoreSyncsAcknowledgedBytesBeforeTruncate(t *testing.T) {
	cases := []struct {
		name           string
		failFirstExact bool
		stallExact     bool
		wantWrites     int
	}{
		{name: "first descriptor", wantWrites: 1},
		{name: "replacement descriptor", failFirstExact: true, wantWrites: 2},
		{name: "both rewrites write nothing", stallExact: true, wantWrites: 2},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var views []exactSyncView
			var exactWrites int
			acknowledged := persistentShortRestore(t, shortRestoreFault{
				stallDirect:    true,
				stallExact:     testCase.stallExact,
				failFirstExact: testCase.failFirstExact,
				exactWrites:    &exactWrites,
				onExactSync: func(file *os.File) {
					info, err := file.Stat()
					if err != nil {
						t.Fatal(err)
					}
					payload, err := os.ReadFile(file.Name())
					if err != nil {
						t.Fatal(err)
					}
					views = append(views, exactSyncView{size: info.Size(), payload: append([]byte(nil), payload...)})
				},
			})
			requireEqual(t, "exact writes", exactWrites, testCase.wantWrites)
			if len(views) != 2 {
				t.Fatalf("exact syncs = %d, want the restored bytes and the shortened length", len(views))
			}
			if views[0].size <= int64(len(acknowledged)) || !bytes.HasPrefix(views[0].payload, acknowledged) {
				t.Fatalf("first sync size %d payload %q, want the longer file with acknowledged bytes", views[0].size, views[0].payload)
			}
			if views[1].size != int64(len(acknowledged)) || !bytes.Equal(views[1].payload, acknowledged) {
				t.Fatalf("second sync size %d payload %q, want the acknowledged file", views[1].size, views[1].payload)
			}
		})
	}
}

func TestPowerLimitSameWidthRollbackSurvivesStalledRestore(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	otherService := openDeclared(t, directory, "resource.synthetic.other", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	sendHeartbeat(t, otherService, later(at, time.Second))
	written, err := service.WriteFailsafePower(later(at, 2*time.Second), 800)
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
	previousDirect := directRestoredConfiguration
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
	finishRestoredConfiguration = func(*os.File, []byte, int64) (int, error) {
		return 0, errors.New("continuation stalled")
	}
	directRestoredConfiguration = func(*os.File, []byte, int64) (int, error) {
		return 0, errors.New("direct write stalled")
	}
	t.Cleanup(func() {
		syncDirectory = previousSync
		restorePublishedConfiguration = previousRestore
		writeRestoredConfiguration = previousWrite
		commitRestoredConfiguration = previousCommit
		finishRestoredConfiguration = previousFinish
		directRestoredConfiguration = previousDirect
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 900)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("same-width rollback err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the same-width rollback stalled")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(800))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(payload, acknowledged) {
		t.Fatalf("restored configuration = %q, acknowledged %q", payload, acknowledged)
	}
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open after same-width rollback err = %v", err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(800))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded obligation", reloaded.Obligation().Watts, int64(800))
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open other after same-width rollback err = %v", err)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
}

func TestPowerLimitFailedTruncationDoesNotAdoptSplicedFailsafe(t *testing.T) {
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
	previousDirect := directRestoredConfiguration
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
		if offset != 0 {
			return 0, errors.New("short write persists")
		}
		return writeSplicedFailsafePrefix(directory, file, payload)
	}
	directRestoredConfiguration = func(file *os.File, payload []byte, offset int64) (int, error) {
		if err := file.Close(); err != nil {
			return 0, err
		}
		return 0, errors.New("direct write stalled")
	}
	t.Cleanup(func() {
		syncDirectory = previousSync
		restorePublishedConfiguration = previousRestore
		writeRestoredConfiguration = previousWrite
		commitRestoredConfiguration = previousCommit
		finishRestoredConfiguration = previousFinish
		directRestoredConfiguration = previousDirect
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("failed truncation err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after truncation failed")
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(payload), " 9100") || strings.Contains(string(payload), " 9000") || strings.Contains(string(payload), " 1100\n") {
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
		t.Fatalf("open after failed truncation err = %v", err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded obligation", reloaded.Obligation().Watts, int64(900))
	other, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatalf("open other after failed truncation err = %v", err)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other duration", other.Failsafe().Duration, 4*time.Hour)
	requireEqual(t, "other power origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "other duration origin", other.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "other obligation", other.Obligation().Watts, int64(700))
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
