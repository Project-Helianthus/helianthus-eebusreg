package operations

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPowerLimitOpenPrefersUnconfirmedPreviousImage(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, configurationFileName)
	previous := configurationHeader + "\na consumption power 900\nb production power 700\n"
	candidate := configurationHeader + "\na consumption power 1100\nb production power 700\n"
	for name, image := range map[string]string{path: candidate, filepath.Join(directory, configurationPreviousName): previous} {
		if err := os.WriteFile(name, []byte(image), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	service := openDeclared(t, directory, "a", UseCaseConsumption, 815, "synthetic-evse", baseTime())
	requireEqual(t, "acknowledged power", service.Failsafe().Watts, int64(900))
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "restored image", string(image), previous)
}

func TestPowerLimitPublicationFaults(t *testing.T) {
	for _, layout := range []publicationLayout{
		{name: "first-write-one-binding"},
		{name: "first-write-two-bindings", other: true},
		{name: "insert-beside-acknowledged-binding", other: true, otherWritten: true, newPower: 500},
		{name: "later-write-one-binding", targetWritten: true},
		{name: "later-write-same-resource", targetWritten: true, other: true, otherWritten: true, sameResource: true},
		{name: "later-write-same-use", targetWritten: true, other: true, otherWritten: true, sameUse: true},
		{name: "later-write-two-bindings", targetWritten: true, other: true, otherWritten: true},
	} {
		t.Run(layout.name, func(t *testing.T) {
			for _, step := range []string{
				"previous-write", "previous-sync", "previous-close", "previous-rename", "previous-directory-sync",
				"candidate-write", "candidate-zero-byte-write", "candidate-sync", "candidate-close", "candidate-rename", "candidate-directory-sync",
				"previous-remove", "final-directory-sync",
			} {
				t.Run(step, func(t *testing.T) {
					assertPowerLimitPublicationFault(t, layout, step)
				})
			}
		})
	}
}

type publicationLayout struct {
	name          string
	targetWritten bool
	other         bool
	otherWritten  bool
	sameResource  bool
	sameUse       bool
	newPower      int64
}

func assertPowerLimitPublicationFault(t *testing.T, layout publicationLayout, step string) {
	t.Helper()
	directory := t.TempDir()
	at := baseTime()
	target := openDeclared(t, directory, "a", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, target, later(at, time.Second))
	if layout.targetWritten {
		acknowledgeConfiguration(t, target, 900, 3*time.Hour)
	}

	otherResource, otherUse := "b", UseCaseProduction
	if layout.sameResource {
		otherResource = "a"
	}
	if layout.sameUse {
		otherUse = UseCaseConsumption
	}
	var otherFailsafe Failsafe
	if layout.other {
		other := openDeclared(t, directory, otherResource, otherUse, 640, "synthetic-output", at)
		if layout.otherWritten {
			sendHeartbeat(t, other, later(at, time.Second))
			acknowledgeConfiguration(t, other, 700, 4*time.Hour)
		}
		otherFailsafe = other.Failsafe()
	}

	path := filepath.Join(directory, configurationFileName)
	previous := readPublicationImage(t, path)
	power := layout.newPower
	if power == 0 {
		power = 1100
	}
	candidate := fmt.Sprintf("power-limit-configuration 1\na consumption power %d\n", power)
	if layout.targetWritten {
		candidate += "a consumption duration 10800000000000\n"
	}
	if layout.otherWritten {
		candidate += fmt.Sprintf("%s %s power 700\n%s %s duration 14400000000000\n", otherResource, otherUse, otherResource, otherUse)
	}

	targetFailsafe := target.Failsafe()
	fault := installPublicationFault(t, step)
	decision, err := target.WriteFailsafePower(later(at, 3*time.Second), power)
	fault.restore()

	requireEqual(t, "injected fault count", fault.hits, 1)
	if !errors.Is(err, errConfiguration) || decision.Reply == ReplyACK {
		t.Fatalf("faulty write reply = %v, err = %v", decision.Reply, err)
	}
	requireEqual(t, "live configuration", target.Failsafe(), targetFailsafe)

	published := previous
	switch step {
	case "candidate-directory-sync", "previous-remove", "final-directory-sync":
		published = candidate
	}
	requireEqual(t, "complete image before reopen", readPublicationImage(t, path), published)
	if layout.other {
		reloaded := openDeclared(t, directory, otherResource, otherUse, 640, "synthetic-output", at)
		requireEqual(t, "other configuration after reopen", reloaded.Failsafe(), otherFailsafe)
	}
	reloaded := openDeclared(t, directory, "a", UseCaseConsumption, 815, "synthetic-evse", at)
	reopened := readPublicationImage(t, path)
	wantImage := previous
	if step == "final-directory-sync" && reopened == candidate {
		wantImage = candidate
		targetFailsafe.Watts = power
		targetFailsafe.PowerOrigin = OriginEnergyGuard
	}
	requireEqual(t, "main image after reopen", reopened, wantImage)
	requireEqual(t, "target configuration after reopen", reloaded.Failsafe(), targetFailsafe)
}

func acknowledgeConfiguration(t *testing.T, service *Service, watts int64, duration time.Duration) {
	t.Helper()
	at := later(baseTime(), 2*time.Second)
	written, err := service.WriteFailsafePower(at, watts)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "power reply", written.Reply, ReplyACK)
	written, err = service.WriteFailsafeDuration(at, duration)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "duration reply", written.Reply, ReplyACK)
}

func readPublicationImage(t *testing.T, path string) string {
	t.Helper()
	image, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(image)
}

type publicationFault struct {
	step    string
	hits    int
	restore func()
}

func (fault *publicationFault) failAt(step string) error {
	if step == fault.step {
		fault.hits++
		return errors.New("injected publication failure")
	}
	return nil
}

func installPublicationFault(t *testing.T, step string) *publicationFault {
	t.Helper()
	original, originalDirSync := configurationFileOps, syncDirectory
	fault := &publicationFault{step: step, restore: func() {
		configurationFileOps, syncDirectory = original, originalDirSync
	}}
	t.Cleanup(fault.restore)
	phase := "previous"
	configurationFileOps.write = func(file *os.File, payload []byte) (int, error) {
		if err := fault.failAt(phase + "-zero-byte-write"); err != nil {
			return 0, nil
		}
		if err := fault.failAt(phase + "-write"); err != nil {
			n, writeErr := original.write(file, payload[:1])
			if writeErr != nil {
				t.Fatal(writeErr)
			}
			return n, err
		}
		return original.write(file, payload)
	}
	configurationFileOps.sync = func(file *os.File) error {
		if err := fault.failAt(phase + "-sync"); err != nil {
			return err
		}
		return original.sync(file)
	}
	configurationFileOps.close = func(file *os.File) error {
		if err := original.close(file); err != nil {
			return err
		}
		return fault.failAt(phase + "-close")
	}
	configurationFileOps.rename = func(source, dest string) error {
		if err := fault.failAt(phase + "-rename"); err != nil {
			return err
		}
		return original.rename(source, dest)
	}
	configurationFileOps.remove = func(path string) error {
		if err := fault.failAt("previous-remove"); err != nil {
			return err
		}
		return original.remove(path)
	}
	syncDirectory = func(file *os.File) error {
		if err := fault.failAt(phase + "-directory-sync"); err != nil {
			return err
		}
		if phase == "previous" {
			phase = "candidate"
		} else {
			phase = "final"
		}
		return originalDirSync(file)
	}
	return fault
}

func TestPowerLimitFailedRecoveryKeepsPreviousImageAuthoritative(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "missing-image"
		if existing {
			name = "existing-image"
		}
		t.Run(name, func(t *testing.T) {
			assertPowerLimitFailedRecovery(t, existing)
		})
	}
}

func assertPowerLimitFailedRecovery(t *testing.T, existing bool) {
	t.Helper()
	directory := t.TempDir()
	at := baseTime()
	service := openDeclared(t, directory, "a", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, service, later(at, time.Second))
	if existing {
		acknowledgeConfiguration(t, service, 900, 3*time.Hour)
	}
	acknowledged := service.Failsafe()
	path := filepath.Join(directory, configurationFileName)
	previous := readPublicationImage(t, path)
	if !existing {
		previous = configurationMissingImage
	}
	fault := installPublicationFault(t, "candidate-directory-sync")
	_, err := service.WriteFailsafePower(later(at, 3*time.Second), 1100)
	fault.restore()
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("publication err = %v", err)
	}
	candidate := readPublicationImage(t, path)
	previousPath := filepath.Join(directory, configurationPreviousName)
	requireEqual(t, "recovery image after failure", readPublicationImage(t, previousPath), previous)
	writeSentinel(t, directory, configurationFileName+".leftover.tmp", "ignored draft")

	original := configurationFileOps
	configurationFileOps.rename = func(from, to string) error {
		if from == previousPath && to == path {
			return errors.New("injected restore rename failure")
		}
		return original.rename(from, to)
	}
	configurationFileOps.remove = func(name string) error {
		if name == path {
			return errors.New("injected restore remove failure")
		}
		return original.remove(name)
	}
	t.Cleanup(func() { configurationFileOps = original })

	reloaded := openDeclared(t, directory, "a", UseCaseConsumption, 815, "synthetic-evse", at)
	requireEqual(t, "configuration after failed recovery", reloaded.Failsafe(), acknowledged)
	sendHeartbeat(t, reloaded, later(at, time.Second))
	_, err = reloaded.WriteFailsafeDuration(later(at, 2*time.Second), 5*time.Hour)
	if !errors.Is(err, errConfiguration) {
		t.Fatalf("write before recovery err = %v", err)
	}
	requireEqual(t, "main after failed recovery", readPublicationImage(t, path), candidate)
	requireEqual(t, "previous after failed recovery", readPublicationImage(t, previousPath), previous)

	configurationFileOps = original
	decision, err := reloaded.WriteFailsafeDuration(later(at, 3*time.Second), 5*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "reply after recovery", decision.Reply, ReplyACK)
	reloaded = openDeclared(t, directory, "a", UseCaseConsumption, 815, "synthetic-evse", at)
	requireEqual(t, "power after retry", reloaded.Failsafe().Watts, acknowledged.Watts)
	requireEqual(t, "duration after retry", reloaded.Failsafe().Duration, 5*time.Hour)
	if _, err := os.Stat(previousPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous file after acknowledged retry err = %v", err)
	}
}
