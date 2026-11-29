package operations

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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

// restorePublishedConfiguration puts the previous bytes back when that commit
// fails. A test replaces it to force a rollback failure without directory modes.
var restorePublishedConfiguration = restoreConfiguration

// writeRestoredConfiguration copies acknowledged bytes into the published file.
// A test replaces it to interrupt that copy. A copy that writes nothing is
// retried from the start, because the renamed file already holds the
// unacknowledged bytes.
var writeRestoredConfiguration = func(file *os.File, payload []byte) (int, error) {
	return file.Write(payload)
}

// commitRestoredConfiguration writes the acknowledged bytes again from the
// start after a torn copy. A test replaces it to stop that rewrite.
var commitRestoredConfiguration = func(file *os.File, previous []byte) (int, error) {
	return file.WriteAt(previous, 0)
}

// finishRestoredConfiguration writes acknowledged bytes at an offset. A test
// replaces it to stop after the first differing digit. The caller continues
// from the returned count. A later call that writes nothing cannot extend
// that prefix, so the caller writes the remaining acknowledged bytes.
var finishRestoredConfiguration = func(file *os.File, payload []byte, offset int64) (int, error) {
	return file.WriteAt(payload, offset)
}

// directRestoredConfiguration writes the remaining acknowledged bytes when
// the offset copy adds nothing. A test replaces it to stop that write. A
// write that also adds nothing keeps an image that already matches the
// acknowledged bytes, and otherwise writes those bytes again from the start.
var directRestoredConfiguration = func(file *os.File, payload []byte, offset int64) (int, error) {
	return file.WriteAt(payload, offset)
}

// writeExactRestoredConfiguration rewrites the acknowledged image from the
// start. A test replaces it to make both final positioned writes add nothing.
var writeExactRestoredConfiguration = func(file *os.File, previous []byte) (int, error) {
	return file.WriteAt(previous, 0)
}

// writeSequentialRestoredConfiguration writes acknowledged bytes in order.
// A test replaces it to stop after one byte and fail every later write.
var writeSequentialRestoredConfiguration = func(file *os.File, payload []byte) (int, error) {
	return file.Write(payload)
}

// writeKeptConfiguration writes the intact lines over a torn image.
// A test replaces it to fail that cleanup. Truncation still drops a torn
// binding that sorts last, because those intact lines are already a prefix.
var writeKeptConfiguration = func(file *os.File, payload []byte) (int, error) {
	return file.WriteAt(payload, 0)
}

// truncateRestoredConfiguration shortens a restored file to the acknowledged
// length. A test replaces it so the truncation call itself fails.
var truncateRestoredConfiguration = func(file *os.File, size int64) error {
	return file.Truncate(size)
}

// syncExactRestoredConfiguration commits an exact restore. The restored
// bytes are committed before the file is shortened, and the acknowledged
// length is committed afterward.
var syncExactRestoredConfiguration = func(file *os.File) error {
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
		// A missing file is the empty store. An empty file is a truncated
		// write, and treating it as no records would replace every binding.
		return nil, errConfiguration
	}
	lines := strings.Split(text, "\n")
	if lines[0] != configurationHeader || len(lines) < 2 {
		// A header without a record is not an empty store. The writer removes
		// the file when nothing is stored, so a header alone is truncated.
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
	// Open reads this path. The directory entry is not durable until the sync
	// succeeds, so put the previous bytes back. Creating a rollback file can
	// fail while the existing file is still writable. The fallback copies the
	// acknowledged bytes back and shortens the file only after they are
	// synced. An interruption must not leave the unacknowledged bytes in
	// place. A copy that stops early continues from that offset. If it adds
	// no further byte, the remaining acknowledged bytes are written on this
	// file. If that write also adds nothing, the acknowledged bytes are
	// written from the start. A positioned rewrite that adds nothing is
	// followed by a sequential rewrite of those bytes. Emptying the shared
	// file would drop every binding, and shortening it before the restored
	// bytes are durable would leave the spliced power.
	missing := errors.Is(readErr, os.ErrNotExist)
	if restorePublishedConfiguration(directory, path, previous, missing) != nil {
		if rewriteConfigurationInPlace(path, previous, missing) != nil {
			return errConfiguration
		}
	}
	return errConfiguration
}

// rewriteConfigurationInPlace restores acknowledged bytes without creating a
// directory entry. The rename rollback needs a new file; this path does not.
// Shortening to the acknowledged length happens only after those bytes are
// synced. Truncating first would leave the shared file empty if the copy
// were interrupted.
// A copy that stops on the first differing digit leaves that digit in front
// of the longer published power. The acknowledged bytes continue from that
// offset, so both bindings stay in the acknowledged image. If a later copy
// adds no byte, the remaining acknowledged bytes are written on this file.
// If that write also adds nothing, a same-width repair already on the file
// is kept and the acknowledged bytes are written from the start otherwise.
func rewriteConfigurationInPlace(path string, previous []byte, missing bool) error {
	if missing {
		err := os.Remove(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errConfiguration
		}
		return nil
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return errConfiguration
	}
	written, writeErr := writeRestoredConfiguration(file, previous)
	if writeErr != nil || written != len(previous) {
		n, commitErr := commitRestoredConfiguration(file, previous)
		if commitErr != nil || n != len(previous) {
			if err := writeAcknowledgedBytes(file, previous); err != nil {
				_ = file.Close()
				return errConfiguration
			}
		}
	}
	syncErr := file.Sync()
	var truncErr error
	var trailErr error
	if syncErr == nil {
		truncErr = shortenRestoredConfiguration(file, int64(len(previous)))
	}
	if syncErr == nil && truncErr == nil {
		trailErr = file.Sync()
	}
	closeErr := file.Close()
	if syncErr != nil || truncErr != nil || trailErr != nil || closeErr != nil {
		return errConfiguration
	}
	return nil
}

// writeAcknowledgedBytes copies previous into file from the start. A short
// copy continues at the returned offset. Stopping on the first differing
// digit would leave that digit in front of a longer published power. When a
// copy adds no further byte, the remaining acknowledged bytes are written
// on this file. When that write also adds nothing, the acknowledged image
// stays when it is already restored and is written again from the start
// otherwise. Emptying the file would drop every binding.
func writeAcknowledgedBytes(file *os.File, previous []byte) error {
	offset := 0
	for offset < len(previous) {
		n, writeErr := finishRestoredConfiguration(file, previous[offset:], int64(offset))
		if n < 0 {
			n = 0
		}
		remain := len(previous) - offset
		if n > remain {
			n = remain
		}
		if n == 0 {
			break
		}
		offset += n
		if writeErr != nil {
			// A short copy reports an error after the bytes it did write.
			// Continue at the new offset instead of leaving the spliced power.
			continue
		}
	}
	if offset == len(previous) {
		return nil
	}
	for offset < len(previous) {
		n, writeErr := directRestoredConfiguration(file, previous[offset:], int64(offset))
		if n < 0 {
			n = 0
		}
		remain := len(previous) - offset
		if n > remain {
			n = remain
		}
		if n == 0 {
			// The prefix already copied can be a same-width repair or a
			// spliced power. Do not empty the shared file: that drops every
			// binding, and ignoring a failed truncate leaves the splice.
			if err := restoreExactImage(file, previous); err != nil {
				return err
			}
			return nil
		}
		offset += n
		if writeErr != nil {
			continue
		}
	}
	return nil
}

// restoreExactImage puts previous onto file without shortening the shared
// store to zero. A same-width rollback can already be the acknowledged
// image; emptying it would drop every binding. A longer splice is overwritten
// from the start. When this descriptor cannot finish that write, the same
// path is opened again. When both positioned writes add nothing, a sequential
// write on a new descriptor still installs the acknowledged bytes, so Open
// cannot adopt the spliced power. A sequential copy that stops early keeps
// acknowledged lines and drops a spliced or inserted binding. Truncation
// still removes that binding when it sorts last and the cleanup write fails.
// When no acknowledged binding remains, the file is removed so the next open
// uses the declared fallback instead of rejecting a header. Each successful
// rewrite syncs those bytes before
// shortening the file and syncs the acknowledged length afterward. When that
// shortening fails, the bytes
// past the acknowledged image are blanked so a stale suffix cannot reject
// the restored records.
func restoreExactImage(file *os.File, previous []byte) error {
	if configurationImageMatches(file.Name(), previous) {
		return nil
	}
	if writeExactImage(file, previous) == nil {
		return nil
	}
	replacement, openErr := os.OpenFile(file.Name(), os.O_WRONLY, 0)
	if openErr == nil {
		writeErr := writeExactImage(replacement, previous)
		closeErr := replacement.Close()
		if writeErr == nil && closeErr == nil {
			return nil
		}
	}
	if configurationImageMatches(file.Name(), previous) {
		return nil
	}
	sequential, openErr := os.OpenFile(file.Name(), os.O_WRONLY, 0)
	if openErr != nil {
		return errConfiguration
	}
	writeErr := writeExactSequential(sequential, previous)
	closeErr := sequential.Close()
	if writeErr != nil || closeErr != nil {
		return errConfiguration
	}
	return nil
}

func configurationImageMatches(path string, previous []byte) bool {
	image, err := os.ReadFile(path)
	return err == nil && bytes.Equal(image, previous)
}

func writeExactImage(file *os.File, previous []byte) error {
	n, err := writeExactRestoredConfiguration(file, previous)
	if err != nil || n != len(previous) {
		return errConfiguration
	}
	return finishExactLength(file, previous)
}

// writeExactSequential installs previous when both positioned rewrites stop
// short. It is not one of those rewrites. A copy that stops early keeps the
// acknowledged lines that are still whole.
func writeExactSequential(file *os.File, previous []byte) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return errConfiguration
	}
	written := 0
	for written < len(previous) {
		n, err := writeSequentialRestoredConfiguration(file, previous[written:])
		if n < 0 {
			n = 0
		}
		remain := len(previous) - written
		if n > remain {
			n = remain
		}
		written += n
		if err == nil && n > 0 {
			continue
		}
		if written == len(previous) {
			return finishExactLength(file, previous)
		}
		if configurationImageMatches(file.Name(), previous) {
			return nil
		}
		if dropTornConfigurationTail(file, previous) != nil {
			return errConfiguration
		}
		return errConfiguration
	}
	return finishExactLength(file, previous)
}

// dropTornConfigurationTail keeps the acknowledged lines that are still whole.
// A copy that stops on the first differing digit leaves that digit in front of
// a longer power. Removing that line drops the spliced power. A failed cleanup
// write still truncates when those lines are a prefix, which is the case when
// the torn binding sorts last. A header with no remaining binding is removed:
// Open rejects that file and would not start on the declared fallback.
func dropTornConfigurationTail(file *os.File, previous []byte) error {
	image, err := os.ReadFile(file.Name())
	if err != nil {
		return errConfiguration
	}
	if bytes.Equal(image, previous) {
		return nil
	}
	kept := intactConfiguration(image, previous)
	if !configurationHasRecord(kept) {
		err := os.Remove(file.Name())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errConfiguration
		}
		return nil
	}
	n, writeErr := writeKeptConfiguration(file, kept)
	if n < 0 {
		n = 0
	}
	if n > len(kept) {
		n = len(kept)
	}
	// A torn binding that sorts last leaves the intact lines as a prefix, so
	// truncation removes the splice even when this write fails. A short write
	// that is not a prefix would cut through a later binding, so it stops.
	if (writeErr != nil || n != len(kept)) && !bytes.HasPrefix(image, kept) {
		return errConfiguration
	}
	if err := file.Truncate(int64(len(kept))); err != nil {
		return errConfiguration
	}
	if err := syncExactRestoredConfiguration(file); err != nil {
		return errConfiguration
	}
	return nil
}

// intactConfiguration keeps acknowledged lines. A published line the
// acknowledged image does not contain marks that binding from that line on,
// so a spliced power and the later lines of the same binding are omitted.
// Lines of the binding before the splice stay. An inserted binding is that
// unpublished line: the acknowledged binding that used to occupy the same
// offset is kept when its own line is still intact.
func intactConfiguration(image, previous []byte) []byte {
	lines := configurationLines(image)
	spliceAt := map[string]int{}
	for index, line := range lines {
		binding, parsed := recordBinding(line)
		if parsed && !lineAcknowledged(previous, line) {
			if _, seen := spliceAt[binding]; !seen {
				spliceAt[binding] = index
			}
		}
	}
	var kept []byte
	for index, line := range lines {
		if !keepConfigurationLine(line, previous, spliceAt, index) {
			continue
		}
		kept = append(kept, line...)
		kept = append(kept, '\n')
	}
	return kept
}

func keepConfigurationLine(line, previous []byte, spliceAt map[string]int, index int) bool {
	if string(line) == configurationHeader {
		return true
	}
	binding, parsed := recordBinding(line)
	if !parsed || !lineAcknowledged(previous, line) {
		return false
	}
	start, spliced := spliceAt[binding]
	return !spliced || index < start
}

func configurationLines(payload []byte) [][]byte {
	var lines [][]byte
	rest := payload
	for len(rest) > 0 {
		line, remain, ok := bytes.Cut(rest, []byte{'\n'})
		if !ok {
			break
		}
		rest = remain
		lines = append(lines, line)
	}
	return lines
}

func configurationHasRecord(payload []byte) bool {
	for _, line := range configurationLines(payload) {
		if _, parsed := recordBinding(line); parsed {
			return true
		}
	}
	return false
}

func lineAcknowledged(previous, line []byte) bool {
	if len(line) == 0 {
		return false
	}
	if len(previous) > len(line) && bytes.HasPrefix(previous, line) && previous[len(line)] == '\n' {
		return true
	}
	bounded := make([]byte, len(line)+2)
	bounded[0] = '\n'
	copy(bounded[1:], line)
	bounded[len(bounded)-1] = '\n'
	return bytes.Contains(previous, bounded)
}

func recordBinding(line []byte) (string, bool) {
	fields := bytes.Fields(line)
	if len(fields) != 4 {
		return "", false
	}
	return string(fields[0]) + " " + string(fields[1]), true
}

// finishExactLength makes previous durable before the file is shortened.
// Shortening first can leave a parseable prefix of the unacknowledged power.
// A failed shorten blanks the unacknowledged tail instead of leaving a suffix
// that the next open would reject.
func finishExactLength(file *os.File, previous []byte) error {
	if err := syncExactRestoredConfiguration(file); err != nil {
		return errConfiguration
	}
	if err := shortenRestoredConfiguration(file, int64(len(previous))); err != nil {
		return errConfiguration
	}
	if err := syncExactRestoredConfiguration(file); err != nil {
		return errConfiguration
	}
	return nil
}

func shortenRestoredConfiguration(file *os.File, length int64) error {
	if truncateRestoredConfiguration(file, length) == nil {
		return nil
	}
	return blankRestoredTail(file, length)
}

func blankRestoredTail(file *os.File, length int64) error {
	info, err := file.Stat()
	if err != nil {
		return errConfiguration
	}
	if info.Size() < length {
		return errConfiguration
	}
	extra := info.Size() - length
	if extra == 0 {
		return nil
	}
	blank := bytes.Repeat([]byte{' '}, int(extra))
	n, err := file.WriteAt(blank, length)
	if err != nil || int64(n) != extra {
		return errConfiguration
	}
	return nil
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
