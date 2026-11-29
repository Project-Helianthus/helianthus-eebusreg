package operations

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPowerLimitPowerSourceOrderAndDeclaredInit(t *testing.T) {
	at := baseTime()
	directory := t.TempDir()
	device := int64(11)
	nominal := int64(22)
	declared := int64(33)
	service, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:         "synthetic-evse",
		DeviceFailsafe: &device,
		Nominal:        &nominal,
		Declared:       &declared,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "device watts", service.Failsafe().Watts, int64(11))
	requireEqual(t, "device origin", service.Failsafe().PowerOrigin, OriginDevice)
	device = 99
	requireEqual(t, "copied watts", service.Failsafe().Watts, int64(11))

	negative := int64(-5)
	nominalOnly, err := Open(directory, "resource.synthetic.nominal", UseCaseProduction, Source{
		Family:         "synthetic-inverter",
		DeviceFailsafe: &negative,
		Nominal:        &nominal,
		Declared:       &declared,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "nominal watts", nominalOnly.Failsafe().Watts, int64(22))
	requireEqual(t, "nominal origin", nominalOnly.Failsafe().PowerOrigin, OriginNominal)

	declaredOnly := openDeclared(t, directory, "resource.synthetic.declared", UseCaseConsumption, 815, "synthetic-evse", at)
	requireEqual(t, "declared watts", declaredOnly.Obligation().Watts, int64(815))
	requireEqual(t, "declared origin", declaredOnly.Obligation().PowerOrigin, OriginDeclared)
	requireEqual(t, "declared state", declaredOnly.State(), StateInit)

	hours := 3 * time.Hour
	withDuration, err := Open(directory, "resource.synthetic.duration", UseCaseProduction, Source{
		Family:         "synthetic-inverter",
		Declared:       pointer(640),
		DeviceDuration: &hours,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "device duration", withDuration.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "device duration origin", withDuration.Failsafe().DurationOrigin, OriginDevice)

	short := time.Hour
	long := 25 * time.Hour
	for _, candidate := range []*time.Duration{&short, &long, nil} {
		opened, err := Open(directory, "resource.synthetic.range", UseCaseConsumption, Source{
			Family:         "synthetic-evse",
			Declared:       pointer(10),
			DeviceDuration: candidate,
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "range duration", opened.Failsafe().Duration, failsafeDurationMinimum)
		requireEqual(t, "range origin", opened.Failsafe().DurationOrigin, OriginRangeMinimum)
	}
}

func TestPowerLimitMissingPreconfigurationDoesNotStart(t *testing.T) {
	directory := t.TempDir()
	addresses := writeSentinel(t, directory, "entity-addresses", "resource.synthetic.unit a\n")
	announcements := writeSentinel(t, directory, "announcements", "monitoring unchanged\n")
	service, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{Family: "synthetic-inverter"}, baseTime())
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "started", service.Started(), false)
	requireEqual(t, "loss", service.Loss(), "power limit preconfiguration missing for synthetic-inverter")
	requireEqual(t, "state", service.State(), State(""))
	sentinelUnchanged(t, addresses, "resource.synthetic.unit a\n")
	sentinelUnchanged(t, announcements, "monitoring unchanged\n")
	if _, err := service.WriteLimit(baseTime(), LimitWrite{Active: true, WireWatts: 1, Route: routeResult(RouteResultAccepted, nil)}); !errors.Is(err, errNotStarted) {
		t.Fatalf("write err = %v", err)
	}
	if _, statErr := os.Stat(directory + "/power-limit-configuration"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("missing source wrote configuration: %v", statErr)
	}

	unknown, err := Open(directory, "resource.synthetic.other", UseCaseProduction, Source{}, baseTime())
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "unknown loss", unknown.Loss(), "power limit preconfiguration missing for an unknown device family")
	started := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-inverter", baseTime())
	requireEqual(t, "started loss", started.Loss(), "")
	requireEqual(t, "started state", started.State(), StateInit)
	sentinelUnchanged(t, addresses, "resource.synthetic.unit a\n")
	sentinelUnchanged(t, announcements, "monitoring unchanged\n")
}

func TestPowerLimitMissingSourceRecordsLossWhenAnotherRecordIsMalformed(t *testing.T) {
	directory := t.TempDir()
	payload := "power-limit-configuration 1\nother.resource consumption power -1\n"
	if err := os.WriteFile(directory+"/power-limit-configuration", []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{Family: "synthetic-evse"}, baseTime())
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "started", service.Started(), false)
	requireEqual(t, "loss", service.Loss(), "power limit preconfiguration missing for synthetic-evse")
	requireEqual(t, "state", service.State(), State(""))
	sentinelUnchanged(t, directory+"/power-limit-configuration", payload)
	_, err = Open(directory, "resource.synthetic.kept", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, baseTime())
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("source with a malformed directory err = %v", err)
	}
}

func TestPowerLimitFailsafeConfigurationReloadsForTheSameBinding(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	addresses := writeSentinel(t, directory, "entity-addresses", "resource.synthetic.unit a\n")
	first := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, first, later(at, time.Second))
	written, err := first.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "power reply", written.Reply, ReplyACK)
	requireEqual(t, "power origin", first.Failsafe().PowerOrigin, OriginEnergyGuard)
	durationDecision, err := first.WriteFailsafeDuration(later(at, 3*time.Second), 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "duration reply", durationDecision.Reply, ReplyACK)
	requireEqual(t, "duration clause", durationDecision.Clause, "LPC-002/2")

	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reloaded state", reloaded.State(), StateInit)
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "reloaded power origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded duration", reloaded.Failsafe().Duration, 3*time.Hour)
	requireEqual(t, "reloaded duration origin", reloaded.Failsafe().DurationOrigin, OriginEnergyGuard)
	requireEqual(t, "init watts", reloaded.Obligation().Watts, int64(900))

	other := openDeclared(t, directory, "resource.synthetic.other", UseCaseConsumption, 815, "synthetic-evse", at)
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(815))
	requireEqual(t, "other origin", other.Failsafe().PowerOrigin, OriginDeclared)
	production := openDeclared(t, directory, "resource.synthetic.unit", UseCaseProduction, 640, "synthetic-inverter", at)
	requireEqual(t, "production watts", production.Failsafe().Watts, int64(640))

	blocked, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{Family: "synthetic-evse"}, later(at, 2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "stored value does not start", blocked.Started(), false)
	sentinelUnchanged(t, addresses, "resource.synthetic.unit a\n")
}

func TestPowerLimitDurationRangeIsAcceptedAndPersisted(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	for _, duration := range []time.Duration{failsafeDurationMinimum, 3 * time.Hour, failsafeDurationMaximum} {
		decision, err := service.WriteFailsafeDuration(later(at, 2*time.Second), duration)
		if err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "reply", decision.Reply, ReplyACK)
		requireEqual(t, "duration", service.Failsafe().Duration, duration)
	}
	rejected, err := service.WriteFailsafeDuration(later(at, 3*time.Second), failsafeDurationMinimum-time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "short reply", rejected.Reply, ReplyNACK)
	requireEqual(t, "short clause", rejected.Clause, "LPP-003/2")
	requireEqual(t, "short kept", service.Failsafe().Duration, failsafeDurationMaximum)
	rejected, err = service.WriteFailsafeDuration(later(at, 4*time.Second), failsafeDurationMaximum+time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "long reply", rejected.Reply, ReplyNACK)
	requireEqual(t, "long kept", service.Failsafe().Duration, failsafeDurationMaximum)

	negative, err := service.WriteFailsafePower(later(at, 5*time.Second), -1)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "negative reply", negative.Reply, ReplyNACK)
	requireEqual(t, "negative clause", negative.Clause, "LPP-003/2")
	requireEqual(t, "negative kept", service.Failsafe().Watts, int64(640))

	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "persisted duration", reloaded.Failsafe().Duration, failsafeDurationMaximum)
	requireEqual(t, "persisted watts", reloaded.Failsafe().Watts, int64(640))
	requireEqual(t, "power stayed declared", reloaded.Failsafe().PowerOrigin, OriginDeclared)
}

func TestPowerLimitWhitespaceResourceDoesNotSplitSharedConfiguration(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	kept := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, kept, later(at, time.Second))
	written, err := kept.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "kept reply", written.Reply, ReplyACK)
	for _, resource := range []string{
		"resource.synthetic\u00a0unit",
		"resource.synthetic\u2003unit",
		"resource.synthetic\vunit",
	} {
		_, err := Open(directory, resource, UseCaseConsumption, Source{
			Family:   "synthetic-evse",
			Declared: pointer(815),
		}, at)
		if !errors.Is(err, errResourceKey) {
			t.Fatalf("%q err = %v", resource, err)
		}
	}
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
}

func TestPowerLimitUnrelatedDraftFileSurvivesFailsafeWrite(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	draft := writeSentinel(t, directory, "power-limit-configuration.new", "unrelated-configuration-draft\n")
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseProduction, 640, "synthetic-inverter", at)
	sendHeartbeat(t, service, later(at, time.Second))
	written, err := service.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reply", written.Reply, ReplyACK)
	sentinelUnchanged(t, draft, "unrelated-configuration-draft\n")
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	sentinelUnchanged(t, draft, "unrelated-configuration-draft\n")
}

func TestPowerLimitDirectorySyncFailureRestoresThePreviousFile(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, service, later(at, time.Second))
	written, err := service.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "first reply", written.Reply, ReplyACK)
	previousSync := syncDirectory
	syncDirectory = func(*os.File) error {
		return errors.New("directory sync failed")
	}
	t.Cleanup(func() { syncDirectory = previousSync })
	_, err = service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("sync err = %v", err)
	}
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	requireEqual(t, "live origin", service.Failsafe().PowerOrigin, OriginEnergyGuard)
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "reloaded origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
}

func TestPowerLimitDirectorySyncAndRollbackFailureDoesNotAcknowledge(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, service, later(at, time.Second))
	written, err := service.WriteFailsafePower(later(at, 2*time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "first reply", written.Reply, ReplyACK)
	previousSync := syncDirectory
	syncDirectory = func(*os.File) error {
		return errors.New("directory sync failed")
	}
	previousRestore := restorePublishedConfiguration
	restoreCalls := 0
	restorePublishedConfiguration = func(string, string, []byte, bool) error {
		restoreCalls++
		return errors.New("rollback failed")
	}
	t.Cleanup(func() {
		syncDirectory = previousSync
		restorePublishedConfiguration = previousRestore
	})
	decision, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("sync and rollback err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after directory sync and rollback failed")
	}
	requireEqual(t, "restore calls", restoreCalls, 1)
	requireEqual(t, "live watts", service.Failsafe().Watts, int64(900))
	requireEqual(t, "live origin", service.Failsafe().PowerOrigin, OriginEnergyGuard)
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(payload), " 1100\n") {
		t.Fatalf("unacknowledged power left for the next open: %q", payload)
	}
	reloaded, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "reloaded obligation", reloaded.Obligation().Watts, int64(900))
	requireEqual(t, "reloaded origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
}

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

func TestPowerLimitTornRestoreDoesNotPublishSplicedFailsafe(t *testing.T) {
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
	previousSync := syncDirectory
	previousRestore := restorePublishedConfiguration
	previousWrite := writeRestoredConfiguration
	syncDirectory = func(*os.File) error {
		return errors.New("directory sync failed")
	}
	restorePublishedConfiguration = func(string, string, []byte, bool) error {
		return errors.New("rollback failed")
	}
	writeRestoredConfiguration = func(file *os.File, payload []byte) (int, error) {
		return writeSplicedFailsafePrefix(directory, file, payload)
	}
	t.Cleanup(func() {
		syncDirectory = previousSync
		restorePublishedConfiguration = previousRestore
		writeRestoredConfiguration = previousWrite
	})
	decision, err := first.WriteFailsafePower(later(at, 3*time.Second), 1100)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("torn restore err = %v", err)
	}
	if decision.Reply == ReplyACK {
		t.Fatal("failsafe write was acknowledged after the restore tore")
	}
	requireEqual(t, "live watts", first.Failsafe().Watts, int64(900))
	payload, readErr := os.ReadFile(directory + "/power-limit-configuration")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(payload), " 9100") {
		t.Fatalf("spliced failsafe published: %q", payload)
	}
	reloaded, err := Open(directory, "resource.synthetic.one", UseCaseConsumption, Source{
		Family:   "synthetic-evse",
		Declared: pointer(815),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reloaded watts", reloaded.Failsafe().Watts, int64(900))
	requireEqual(t, "reloaded origin", reloaded.Failsafe().PowerOrigin, OriginEnergyGuard)
	requireEqual(t, "reloaded obligation", reloaded.Obligation().Watts, int64(900))
	other, err := Open(directory, "resource.synthetic.two", UseCaseProduction, Source{
		Family:   "synthetic-inverter",
		Declared: pointer(640),
	}, later(at, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "other watts", other.Failsafe().Watts, int64(700))
	requireEqual(t, "other origin", other.Failsafe().PowerOrigin, OriginEnergyGuard)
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

func writeSplicedFailsafePrefix(directory string, file *os.File, payload []byte) (int, error) {
	published, err := os.ReadFile(directory + "/power-limit-configuration")
	if err != nil {
		return 0, err
	}
	limit := len(payload)
	if len(published) < limit {
		limit = len(published)
	}
	n := 0
	for n < limit && payload[n] == published[n] {
		n++
	}
	if n < len(payload) {
		n++
	}
	wrote, writeErr := file.WriteAt(payload[:n], 0)
	if writeErr != nil {
		return wrote, writeErr
	}
	return wrote, errors.New("interrupted while restoring")
}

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

func TestPowerLimitPersistFailureReplaysTheInitRelease(t *testing.T) {
	at := baseTime()
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		for _, kind := range []string{"power", "duration"} {
			t.Run(string(use)+" "+kind, func(t *testing.T) {
				service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
				sendHeartbeat(t, service, later(at, 100*time.Second))
				previousSync := syncDirectory
				syncDirectory = func(*os.File) error {
					return errors.New("directory sync failed")
				}
				t.Cleanup(func() { syncDirectory = previousSync })
				writeAt := later(at, initWindow)
				var decision Decision
				var err error
				if kind == "power" {
					decision, err = service.WriteFailsafePower(writeAt, 900)
				} else {
					decision, err = service.WriteFailsafeDuration(writeAt, 3*time.Hour)
				}
				if !errors.Is(err, errConfiguration) {
					t.Fatalf("persist err = %v", err)
				}
				if decision.Release || decision.Reply == ReplyACK {
					t.Fatalf("failed write reported %+v", decision)
				}
				requireEqual(t, "state", service.State(), StateInit)
				requireEqual(t, "watts", service.Failsafe().Watts, int64(815))
				requireEqual(t, "duration", service.Failsafe().Duration, failsafeDurationMinimum)
				observed, err := service.Observe(writeAt)
				if err != nil {
					t.Fatal(err)
				}
				requireEqual(t, "release", observed.Release, true)
				requireEqual(t, "clause", observed.Clause, serviceClause(use, "906"))
				requireEqual(t, "observed state", observed.State, StateUnlimitedAutonomous)
			})
		}
	}
}

func TestPowerLimitPersistFailureReplaysFailsafeDurationRelease(t *testing.T) {
	at := baseTime()
	for _, kind := range []string{"power", "duration"} {
		t.Run(kind, func(t *testing.T) {
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
			enterLimited(t, service, at, 1000, 0)
			failedAt := later(at, heartbeatAbsence)
			if _, err := service.Observe(failedAt); err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "entered failsafe", service.State(), StateFailsafe)
			expiry := later(failedAt, failsafeDurationMinimum)
			sendHeartbeat(t, service, later(expiry, -30*time.Second))
			previousSync := syncDirectory
			syncDirectory = func(*os.File) error {
				return errors.New("directory sync failed")
			}
			t.Cleanup(func() { syncDirectory = previousSync })
			var decision Decision
			var err error
			if kind == "power" {
				decision, err = service.WriteFailsafePower(expiry, 900)
			} else {
				decision, err = service.WriteFailsafeDuration(expiry, 3*time.Hour)
			}
			if !errors.Is(err, errConfiguration) {
				t.Fatalf("persist err = %v", err)
			}
			if decision.Release || decision.Reply == ReplyACK {
				t.Fatalf("failed write reported %+v", decision)
			}
			requireEqual(t, "state", service.State(), StateFailsafe)
			requireEqual(t, "watts", service.Failsafe().Watts, int64(815))
			requireEqual(t, "duration", service.Failsafe().Duration, failsafeDurationMinimum)
			observed, err := service.Observe(expiry)
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "release", observed.Release, true)
			requireEqual(t, "clause", observed.Clause, serviceClause(UseCaseConsumption, "922"))
			requireEqual(t, "observed state", observed.State, StateUnlimitedAutonomous)
		})
	}
}

func TestPowerLimitPersistErrorAtExpiryDoesNotConsumeTheRelease(t *testing.T) {
	at := baseTime()
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		for _, kind := range []string{"power", "duration"} {
			t.Run(string(use)+" "+kind, func(t *testing.T) {
				service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
				acceptedAt := enterLimited(t, service, at, activeWire(use), 30*time.Second)
				expiry := later(acceptedAt, 30*time.Second)
				previousSync := syncDirectory
				syncDirectory = func(*os.File) error {
					return errors.New("directory sync failed")
				}
				t.Cleanup(func() { syncDirectory = previousSync })
				var decision Decision
				var err error
				if kind == "power" {
					decision, err = service.WriteFailsafePower(expiry, 900)
				} else {
					decision, err = service.WriteFailsafeDuration(expiry, 3*time.Hour)
				}
				if !errors.Is(err, errConfiguration) {
					t.Fatalf("persist err = %v", err)
				}
				if decision.Release || decision.Reply == ReplyACK {
					t.Fatalf("failed write reported %+v", decision)
				}
				requireEqual(t, "state", service.State(), StateLimited)
				requireEqual(t, "active", service.Limit().Active, true)
				requireEqual(t, "watts", service.Failsafe().Watts, int64(815))
				requireEqual(t, "duration", service.Failsafe().Duration, failsafeDurationMinimum)
				observed, err := service.Observe(expiry)
				if err != nil {
					t.Fatal(err)
				}
				requireEqual(t, "release", observed.Release, true)
				requireEqual(t, "clause", observed.Clause, serviceClause(use, "908"))
				requireEqual(t, "observed state", observed.State, StateUnlimitedControlled)
				requireEqual(t, "observed active", service.Limit().Active, false)
			})
		}
	}
}

func TestPowerLimitRejectsACorruptConfigurationAndABadClock(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(directory+"/power-limit-configuration", []byte("not-a-configuration\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(directory, "resource.synthetic.unit", UseCaseConsumption, Source{Declared: pointer(1)}, baseTime())
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("corrupt file err = %v", err)
	}
	if _, err := Open(directory, "resource has space", UseCaseConsumption, Source{Declared: pointer(1)}, baseTime()); !errors.Is(err, errResourceKey) {
		t.Fatalf("resource err = %v", err)
	}
	if _, err := Open(directory, "", UseCaseConsumption, Source{Declared: pointer(1)}, baseTime()); !errors.Is(err, errResource) {
		t.Fatalf("empty resource err = %v", err)
	}
	if _, err := Open(directory, "resource.synthetic.unit", UseCase("other"), Source{Declared: pointer(1)}, baseTime()); !errors.Is(err, errUseCase) {
		t.Fatalf("use case err = %v", err)
	}
	service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", UseCaseConsumption, 10, "synthetic-evse", baseTime())
	if _, err := service.Observe(baseTime().Add(-time.Second)); !errors.Is(err, errTime) {
		t.Fatalf("clock err = %v", err)
	}
	if _, err := (*Service)(nil).Heartbeat(baseTime()); !errors.Is(err, errAbsent) {
		t.Fatalf("nil err = %v", err)
	}
}
