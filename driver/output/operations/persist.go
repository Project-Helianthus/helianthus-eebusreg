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

// syncDirectory commits the directory entry after a configuration rename.
var syncDirectory = func(file *os.File) error {
	return file.Sync()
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

func (s *Service) persistPower() error {
	return s.persistRecord(func(record *storedRecord) {
		record.hasPower = true
		record.power = s.failsafeWatts
	})
}

func (s *Service) persistDuration() error {
	return s.persistRecord(func(record *storedRecord) {
		record.hasDuration = true
		record.duration = s.failsafeDuration
	})
}

func (s *Service) persistRecord(update func(*storedRecord)) error {
	persistGate.Lock()
	defer persistGate.Unlock()
	records, err := loadConfiguration(s.directory)
	if err != nil {
		return err
	}
	key := configurationKey(s.resource, s.use)
	record := records[key]
	update(&record)
	if record.hasPower || record.hasDuration {
		records[key] = record
	} else {
		delete(records, key)
	}
	return storeConfiguration(s.directory, records)
}

func loadConfiguration(directory string) (map[string]storedRecord, error) {
	payload, err := os.ReadFile(filepath.Join(directory, configurationFileName))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]storedRecord{}, nil
	}
	if err != nil {
		return nil, errConfiguration
	}
	text := strings.TrimSpace(string(payload))
	if text == "" {
		return map[string]storedRecord{}, nil
	}
	lines := strings.Split(text, "\n")
	if lines[0] != configurationHeader {
		return nil, errConfiguration
	}
	records := map[string]storedRecord{}
	for _, line := range lines[1:] {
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

func storeConfiguration(directory string, records map[string]storedRecord) error {
	if len(storedKeys(records)) == 0 {
		err := os.Remove(filepath.Join(directory, configurationFileName))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errConfiguration
		}
		return nil
	}
	return writeConfiguration(directory, renderConfiguration(records))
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

func writeConfiguration(directory string, payload []byte) error {
	handle, err := os.Open(directory)
	if err != nil {
		return errConfiguration
	}
	info, err := handle.Stat()
	if err != nil || !info.IsDir() {
		_ = handle.Close()
		return errConfiguration
	}
	path := filepath.Join(directory, configurationFileName)
	previous, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		_ = handle.Close()
		return errConfiguration
	}
	file, err := os.CreateTemp(directory, configurationTempPattern)
	if err != nil {
		_ = handle.Close()
		return errConfiguration
	}
	temporary := file.Name()
	_, writeErr := file.Write(payload)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(temporary)
		_ = handle.Close()
		return errConfiguration
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		_ = handle.Close()
		return errConfiguration
	}
	dirSyncErr := syncDirectory(handle)
	dirCloseErr := handle.Close()
	if dirSyncErr == nil && dirCloseErr == nil {
		return nil
	}
	// The renamed file is what Open reads, but the directory entry is not
	// durable until this sync succeeds. Put the previous bytes back so a
	// failed write does not become the next open. If that rollback fails too,
	// still report failure: the new bytes were not synced and may disappear
	// after a crash, so they must not be acknowledged.
	if restoreConfiguration(directory, path, previous, errors.Is(readErr, os.ErrNotExist)) != nil {
		return errConfiguration
	}
	return errConfiguration
}

func restoreConfiguration(directory, path string, previous []byte, missing bool) error {
	if missing {
		err := os.Remove(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errConfiguration
		}
		return nil
	}
	file, err := os.CreateTemp(directory, configurationTempPattern)
	if err != nil {
		return errConfiguration
	}
	temporary := file.Name()
	_, writeErr := file.Write(previous)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(temporary)
		return errConfiguration
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return errConfiguration
	}
	return nil
}
