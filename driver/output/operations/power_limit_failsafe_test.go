package operations

import (
	"errors"
	"os"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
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
	requireEqual(t, "loss", service.Loss(), "power limit preconfiguration missing for synthetic-inverter resource.synthetic.unit: no consumption failsafe limit, nominal maximum or configured current with connector phases; set -eebus-power-limit-fallbacks consumption:<watts>:resource.synthetic.unit")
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
	requireEqual(t, "unknown loss", unknown.Loss(), "power limit preconfiguration missing for an unknown device family resource.synthetic.other: no production failsafe limit or nominal maximum; set -eebus-power-limit-fallbacks production:<watts>:resource.synthetic.other")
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
	requireEqual(t, "loss", service.Loss(), "power limit preconfiguration missing for synthetic-evse resource.synthetic.unit: no consumption failsafe limit, nominal maximum or configured current with connector phases; set -eebus-power-limit-fallbacks consumption:<watts>:resource.synthetic.unit")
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

func deviceFact(candidate, pack, fact, dimension, resource, value, unit, binding, source, epoch string) semreg.FactCandidate {
	result := quantityFact("candidate:device:"+candidate, fact, dimension, resource, value, unit, "", "", "",
		evseSpec{binding: binding, epoch: epoch, generation: "1"})
	result.Key.PackID = semreg.DefinitionID(pack)
	sourceID := semreg.SourceID(source)
	result.Origin.SourceID = &sourceID
	return result
}

func evseDeviceFact(fact, value, unit string) semreg.FactCandidate {
	return deviceFact(fact, packEnergy, fact, dimensionSubject, plantEVSE, value, unit, plantBinding, plantDriverSrc, plantDriverEpoch)
}

func pvDeviceFact(pack, fact, dimension, value, unit string) semreg.FactCandidate {
	return deviceFact(fact, pack, fact, dimension, plantInverter, value, unit,
		"binding:inverter:01", "source:inverter:01", "source-epoch:inverter:01")
}

func declaredWatts(value string) *semreg.Quantity {
	return &semreg.Quantity{Number: canonicalDecimal(value), Unit: unitWatt}
}

type sourceStep struct {
	name     string
	capture  Capture
	declared *semreg.Quantity
	watts    int64
	origin   Origin
}

func checkSourceSteps(t *testing.T, resource string, use UseCase, steps []sourceStep) {
	t.Helper()
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			source, admitted := step.capture.PowerLimitSource(resource, use, step.declared)
			requireEqual(t, "admitted", admitted, true)
			service, err := Open(t.TempDir(), resource, use, source, baseTime())
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "started", service.Started(), step.origin != "")
			requireEqual(t, "watts", service.Failsafe().Watts, step.watts)
			requireEqual(t, "origin", service.Failsafe().PowerOrigin, step.origin)
		})
	}
}

func TestPowerLimitDeviceSourceOrderForACharger(t *testing.T) {
	failsafe := evseDeviceFact("energy.limit.consumption_failsafe_power", "4000", unitWatt)
	nominal := evseDeviceFact("energy.nameplate.consumption_nominal_maximum", "11500", unitWatt)
	capture := func(configured string, phases []phaseInput, facts ...semreg.FactCandidate) Capture {
		return measureCapture(publishEVSE(t, evseSpec{configured: configured, phases: phases, device: facts}), plantLateTicks)
	}
	three := threePhases("235", "235", "235")
	declared := declaredWatts("3000")
	checkSourceSteps(t, plantEVSE, UseCaseConsumption, []sourceStep{
		{"device failsafe", capture("16", three, failsafe, nominal), declared, 4000, OriginDevice},
		{"nominal maximum", capture("16", three, nominal), declared, 11500, OriginNominal},
		{"configured current of three phases", capture("16", three), declared, 11040, originConfigured},
		{"configured current of one phase", capture("16", threePhases("235")), declared, 3680, originConfigured},
		{"configured current without phases", capture("16", nil), declared, 3000, OriginDeclared},
		{"declared fallback", capture("", three), declared, 3000, OriginDeclared},
		{"no value", capture("", three), nil, 0, ""},
	})
}

func TestPowerLimitDeviceSourceOrderForAnInverter(t *testing.T) {
	failsafe := pvDeviceFact(packEnergy, "energy.limit.production_failsafe_power", dimensionSubject, "4000", unitWatt)
	own := pvDeviceFact(packPV, "pv.nameplate.production_nominal_maximum", dimensionInverter, "6000", unitWatt)
	energy := pvDeviceFact(packEnergy, "energy.nameplate.production_nominal_maximum", dimensionSubject, "6500", unitWatt)
	capture := func(facts ...semreg.FactCandidate) Capture {
		return measureCapture(publishPV(t, pvSpec{device: facts}), plantLateTicks)
	}
	declared := declaredWatts("3000")
	checkSourceSteps(t, plantInverter, UseCaseProduction, []sourceStep{
		{"device failsafe", capture(failsafe, own, energy), declared, 4000, OriginDevice},
		{"inverter nominal maximum", capture(own, energy), declared, 6000, OriginNominal},
		{"energy nominal maximum", capture(energy), declared, 6500, OriginNominal},
		{"declared fallback", capture(), declared, 3000, OriginDeclared},
		{"no value", capture(), nil, 0, ""},
	})
}

func TestPowerLimitDeviceValuesMatchTheWholeFactKey(t *testing.T) {
	const failsafe = "energy.limit.consumption_failsafe_power"
	published := evseDeviceFact(failsafe, "4000", unitWatt)
	capture := measureCapture(publishEVSE(t, evseSpec{device: []semreg.FactCandidate{published}}), plantLateTicks)
	view, err := evaluateCapture(capture)
	if err != nil {
		t.Fatal(err)
	}
	value := capture.wholeValue(view, packEnergy, failsafe, dimensionSubject, plantEVSE, unitWatt)
	if value == nil || *value != 4000 {
		t.Fatalf("published value = %v", value)
	}
	for name, lookup := range map[string][5]string{
		"pack":      {packEVSE, failsafe, dimensionSubject, plantEVSE, unitWatt},
		"fact":      {packEnergy, "energy.limit.production_failsafe_power", dimensionSubject, plantEVSE, unitWatt},
		"dimension": {packEnergy, failsafe, dimensionEVSE, plantEVSE, unitWatt},
		"resource":  {packEnergy, failsafe, dimensionSubject, plantConnector, unitWatt},
		"unit":      {packEnergy, failsafe, dimensionSubject, plantEVSE, unitAmpere},
	} {
		if got := capture.wholeValue(view, lookup[0], lookup[1], lookup[2], lookup[3], lookup[4]); got != nil {
			t.Errorf("another %s matched %d", name, *got)
		}
	}
	other := capture
	other.Snapshot.Facts = append([]semreg.FactEnvelope(nil), capture.Snapshot.Facts...)
	for index := range other.Snapshot.Facts {
		other.Snapshot.Facts[index].Key.PackVersion = "2.0.0"
	}
	if got := other.wholeValue(view, packEnergy, failsafe, dimensionSubject, plantEVSE, unitWatt); got != nil {
		t.Errorf("another pack version matched %d", *got)
	}
	aged := capture
	aged.Context.EvaluateMonotonic.Nanoseconds = "200000000000"
	if source, _ := aged.PowerLimitSource(plantEVSE, UseCaseConsumption, nil); source.DeviceFailsafe != nil {
		t.Errorf("a stale value was used: %d", *source.DeviceFailsafe)
	}
}

func TestPowerLimitDeviceDurationRange(t *testing.T) {
	for _, test := range []struct {
		seconds string
		want    time.Duration
		origin  Origin
	}{
		{"3600", 2 * time.Hour, OriginRangeMinimum},
		{"7200", 2 * time.Hour, OriginDevice},
		{"10800", 3 * time.Hour, OriginDevice},
		{"86400", 24 * time.Hour, OriginDevice},
		{"90000", 2 * time.Hour, OriginRangeMinimum},
	} {
		for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
			t.Run(string(use)+" "+test.seconds, func(t *testing.T) {
				fact := "energy.limit." + string(use) + "_failsafe_duration_minimum"
				resource := plantEVSE
				var capture Capture
				if use == UseCaseConsumption {
					capture = measureCapture(publishEVSE(t, evseSpec{device: []semreg.FactCandidate{evseDeviceFact(fact, test.seconds, unitSecond)}}), plantLateTicks)
				} else {
					resource = plantInverter
					capture = measureCapture(publishPV(t, pvSpec{device: []semreg.FactCandidate{pvDeviceFact(packEnergy, fact, dimensionSubject, test.seconds, unitSecond)}}), plantLateTicks)
				}
				source, _ := capture.PowerLimitSource(resource, use, declaredWatts("3000"))
				service, err := Open(t.TempDir(), resource, use, source, baseTime())
				if err != nil {
					t.Fatal(err)
				}
				requireEqual(t, "duration", service.Failsafe().Duration, test.want)
				requireEqual(t, "origin", service.Failsafe().DurationOrigin, test.origin)
			})
		}
	}
}

func TestPowerLimitLaterSourceFollowsTheOrder(t *testing.T) {
	at := baseTime()
	var follow func(Source) bool
	service, err := Open(t.TempDir(), "resource.synthetic.unit", UseCaseConsumption, Source{
		Declared: pointer(3000), Follow: func(apply func(Source) bool) { follow = apply },
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	hours := 4 * time.Hour
	for _, step := range []struct {
		name     string
		source   Source
		changed  bool
		watts    int64
		origin   Origin
		duration time.Duration
	}{
		{"configured current", Source{Configured: pointer(11040), Declared: pointer(3000)}, true, 11040, originConfigured, 2 * time.Hour},
		{"configured current changes", Source{Configured: pointer(6900)}, true, 6900, originConfigured, 2 * time.Hour},
		{"nominal maximum", Source{Nominal: pointer(11500), Configured: pointer(6900)}, true, 11500, OriginNominal, 2 * time.Hour},
		{"a later step is ignored", Source{Configured: pointer(6900), Declared: pointer(3000)}, false, 11500, OriginNominal, 2 * time.Hour},
		{"device values", Source{DeviceFailsafe: pointer(4000), DeviceDuration: &hours}, true, 4000, OriginDevice, hours},
		{"values that disappear are kept", Source{}, false, 4000, OriginDevice, hours},
	} {
		requireEqual(t, step.name+" changed", follow(step.source), step.changed)
		requireEqual(t, step.name+" watts", service.Failsafe().Watts, step.watts)
		requireEqual(t, step.name+" origin", service.Failsafe().PowerOrigin, step.origin)
		requireEqual(t, step.name+" duration", service.Failsafe().Duration, step.duration)
	}
	enterLimited(t, service, at, 1000, 0)
	requireEqual(t, "changed while limited", follow(Source{DeviceFailsafe: pointer(5000)}), false)
	requireEqual(t, "watts while limited", service.Failsafe().Watts, int64(4000))
}

func TestPowerLimitPeerValueWinsAfterRestart(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			directory, at := t.TempDir(), baseTime()
			hours := 5 * time.Hour
			device := Source{DeviceFailsafe: pointer(4000), DeviceDuration: &hours, Nominal: pointer(11500)}
			first, err := Open(directory, "resource.synthetic.unit", use, device, at)
			if err != nil {
				t.Fatal(err)
			}
			sendHeartbeat(t, first, later(at, time.Second))
			if _, err := first.WriteFailsafePair(later(at, 2*time.Second), 900, 3*time.Hour); err != nil {
				t.Fatal(err)
			}
			var follow func(Source) bool
			device.Follow = func(apply func(Source) bool) { follow = apply }
			restarted, err := Open(directory, "resource.synthetic.unit", use, device, later(at, time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "later device values", follow(Source{DeviceFailsafe: pointer(5000), DeviceDuration: &hours}), false)
			requireEqual(t, "watts", restarted.Failsafe().Watts, int64(900))
			requireEqual(t, "power origin", restarted.Failsafe().PowerOrigin, OriginEnergyGuard)
			requireEqual(t, "duration", restarted.Failsafe().Duration, 3*time.Hour)
			requireEqual(t, "duration origin", restarted.Failsafe().DurationOrigin, OriginEnergyGuard)
		})
	}
}
