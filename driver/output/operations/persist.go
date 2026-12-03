package operations

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const configurationFileName = "power-limit-configuration"

const configurationHeader = "power-limit-configuration 1"

const configurationTempPattern = configurationFileName + ".*.tmp"

var persistGate sync.Mutex

var errApprovalExpired = errors.New("power limit write approval expired")

const configurationPreviousName = configurationFileName + ".previous"

const configurationMissingImage = "missing power-limit-configuration\n"

var syncDirectory = (*os.File).Sync

var configurationFileOps = struct {
	write  func(*os.File, []byte) (int, error)
	sync   func(*os.File) error
	close  func(*os.File) error
	rename func(string, string) error
	remove func(string) error
}{
	write:  (*os.File).Write,
	sync:   (*os.File).Sync,
	close:  (*os.File).Close,
	rename: os.Rename,
	remove: os.Remove,
}

type storedRecord struct {
	hasPower    bool
	power       int64
	hasDuration bool
	duration    time.Duration
}

func configurationKey(resource string, use UseCase) string {
	return resource + "\n" + string(use)
}

func (s *Service) persistPower(approval []func() bool) error {
	return s.persistRecord(approval, func(record *storedRecord) {
		record.hasPower = true
		record.power = s.failsafeWatts
	})
}

func (s *Service) persistDuration(approval []func() bool) error {
	return s.persistRecord(approval, func(record *storedRecord) {
		record.hasDuration = true
		record.duration = s.failsafeDuration
	})
}

func (s *Service) persistRecord(approval []func() bool, update func(*storedRecord)) error {
	persistGate.Lock()
	defer persistGate.Unlock()
	if approvalExpired(approval) {
		return errApprovalExpired
	}
	records, previous, err := readConfiguration(s.directory, true)
	if err != nil {
		return err
	}
	key := configurationKey(s.resource, s.use)
	record := records[key]
	update(&record)
	records[key] = record
	return writeConfiguration(s.directory, previous, renderConfiguration(records), approval)
}

func approvalExpired(approval []func() bool) bool {
	for _, open := range approval {
		if open != nil && !open() {
			return true
		}
	}
	return false
}

func loadConfiguration(directory string) (map[string]storedRecord, error) {
	records, _, err := readConfiguration(directory, false)
	return records, err
}

func readConfiguration(directory string, requireRecovery bool) (map[string]storedRecord, []byte, error) {
	path := filepath.Join(directory, configurationFileName)
	previous := filepath.Join(directory, configurationPreviousName)
	payload, err := os.ReadFile(previous)
	if errors.Is(err, os.ErrNotExist) {
		payload, err = os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return map[string]storedRecord{}, nil, nil
		}
		if err != nil {
			return nil, nil, errConfiguration
		}
		records, err := parseConfiguration(payload)
		return records, payload, err
	}
	if err != nil {
		return nil, nil, errConfiguration
	}
	if string(payload) == configurationMissingImage {
		if err := recoverMissingConfiguration(directory, path, previous); err != nil && requireRecovery {
			return nil, nil, err
		}
		return map[string]storedRecord{}, nil, nil
	}
	records, err := parseConfiguration(payload)
	if err != nil {
		return nil, nil, err
	}
	if err := configurationFileOps.rename(previous, path); err != nil && requireRecovery {
		return nil, nil, errConfiguration
	}
	return records, payload, nil
}

func recoverMissingConfiguration(directory, path, previous string) error {
	handle, err := os.Open(directory)
	if err != nil {
		return errConfiguration
	}
	defer func() { _ = handle.Close() }()
	if err := configurationFileOps.remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errConfiguration
	}
	if err := syncDirectory(handle); err != nil {
		return errConfiguration
	}
	if err := configurationFileOps.remove(previous); err != nil {
		return errConfiguration
	}
	return nil
}

func parseConfiguration(payload []byte) (map[string]storedRecord, error) {
	text := strings.TrimSpace(string(payload))
	lines := strings.Split(text, "\n")
	if lines[0] != configurationHeader || len(lines) < 2 {
		return nil, errConfiguration
	}
	records := map[string]storedRecord{}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		record, key, err := parseConfigurationLine(line)
		if err != nil {
			return nil, err
		}
		current := records[key]
		if record.hasPower {
			if current.hasPower {
				return nil, errConfiguration
			}
			current.hasPower = true
			current.power = record.power
		}
		if record.hasDuration {
			if current.hasDuration {
				return nil, errConfiguration
			}
			current.hasDuration = true
			current.duration = record.duration
		}
		records[key] = current
	}
	return records, nil
}

func parseConfigurationLine(line string) (storedRecord, string, error) {
	fields := strings.Fields(line)
	if len(fields) != 4 {
		return storedRecord{}, "", errConfiguration
	}
	resource, useName, kind, value := fields[0], fields[1], fields[2], fields[3]
	use := UseCase(useName)
	if !knownUse(use) || containsWhitespace(resource) {
		return storedRecord{}, "", errConfiguration
	}
	key := configurationKey(resource, use)
	switch kind {
	case "power":
		watts, err := strconv.ParseInt(value, 10, 64)
		if err != nil || watts < 0 {
			return storedRecord{}, "", errConfiguration
		}
		return storedRecord{hasPower: true, power: watts}, key, nil
	case "duration":
		nanoseconds, err := strconv.ParseInt(value, 10, 64)
		if err != nil || nanoseconds < 0 {
			return storedRecord{}, "", errConfiguration
		}
		duration := time.Duration(nanoseconds)
		if !durationInRange(duration) {
			return storedRecord{}, "", errConfiguration
		}
		return storedRecord{hasDuration: true, duration: duration}, key, nil
	default:
		return storedRecord{}, "", errConfiguration
	}
}

func storedKeys(records map[string]storedRecord) []string {
	keys := make([]string, 0, len(records))
	for key, record := range records {
		if record.hasPower || record.hasDuration {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

func renderConfiguration(records map[string]storedRecord) []byte {
	var builder strings.Builder
	builder.WriteString(configurationHeader)
	builder.WriteByte('\n')
	for _, key := range storedKeys(records) {
		resource, use, _ := strings.Cut(key, "\n")
		record := records[key]
		if record.hasPower {
			fmt.Fprintf(&builder, "%s %s power %d\n", resource, use, record.power)
		}
		if record.hasDuration {
			fmt.Fprintf(&builder, "%s %s duration %d\n", resource, use, record.duration.Nanoseconds())
		}
	}
	return []byte(builder.String())
}

func writeConfiguration(directory string, previous, payload []byte, approval []func() bool) error {
	handle, err := os.Open(directory)
	if err != nil {
		return errConfiguration
	}
	defer func() { _ = handle.Close() }()

	if previous == nil {
		previous = []byte(configurationMissingImage)
	}
	previousPath := filepath.Join(directory, configurationPreviousName)
	if err := publishConfiguration(directory, previousPath, previous); err != nil {
		return err
	}
	if err := syncDirectory(handle); err != nil {
		return errConfiguration
	}

	path := filepath.Join(directory, configurationFileName)
	if err := publishConfiguration(directory, path, payload); err != nil {
		return err
	}
	if err := syncDirectory(handle); err != nil {
		return errConfiguration
	}
	if approvalExpired(approval) {
		return errApprovalExpired
	}
	if err := configurationFileOps.remove(previousPath); err != nil {
		return errConfiguration
	}
	syncErr := syncDirectory(handle)
	if approvalExpired(approval) {
		if err := publishConfiguration(directory, previousPath, previous); err != nil {
			return err
		}
		if err := syncDirectory(handle); err != nil {
			return errConfiguration
		}
		return errApprovalExpired
	}
	if syncErr != nil {
		return errConfiguration
	}
	return nil
}

func publishConfiguration(directory, path string, payload []byte) error {
	file, err := os.CreateTemp(directory, configurationTempPattern)
	if err != nil {
		return errConfiguration
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	written, writeErr := configurationFileOps.write(file, payload)
	var syncErr error
	if writeErr == nil && written == len(payload) {
		syncErr = configurationFileOps.sync(file)
	}
	closeErr := configurationFileOps.close(file)
	if writeErr != nil || written != len(payload) || syncErr != nil || closeErr != nil {
		return errConfiguration
	}
	if err := configurationFileOps.rename(temporary, path); err != nil {
		return errConfiguration
	}
	return nil
}
