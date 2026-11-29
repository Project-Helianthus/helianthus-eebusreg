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
// A failed truncation blanks that tail so the splice is not what the next
// open loads.
var writeKeptConfiguration = func(file *os.File, payload []byte) (int, error) {
	return file.WriteAt(payload, 0)
}

// republishKeptConfiguration publishes intact lines as a new file when the
// in-place cleanup cannot replace a leading splice. A test replaces it to
// fail that publication. If publication fails, the torn lines are blanked.
// If that write also fails, the intact lines are installed in place.
var republishKeptConfiguration = publishKeptConfiguration

// writeBlankedConfiguration writes the torn image with unkept lines blanked.
// A test replaces it to fail that write.
var writeBlankedConfiguration = func(file *os.File, payload []byte) (int, error) {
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
		if strings.TrimSpace(line) == "" {
			// Salvage blanks a torn binding in place. Those lines are not
			// records. A whitespace-only file is already rejected above.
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
	// The directory entry is not durable until the sync succeeds, so put the
	// previous bytes back. A failed rollback copies them in place. Emptying
	// the shared file would drop every binding, and a spliced power must not
	// remain for the next open.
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

// restoreExactImage puts previous onto file without emptying the shared
// store. Positioned rewrites run first. A sequential copy that stops early
// keeps each intact acknowledged field and drops a spliced power. A stale
// digit suffix is not part of the last token. A successful rewrite syncs
// before shortening, and a failed shorten blanks the tail.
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
// A torn binding that sorts last is a prefix and is cut even when cleanup
// cannot write it. A leading splice is published again, or blanked, and the
// intact lines stay if that blank cannot be written. A header with no
// remaining binding is removed so the next open uses the declared fallback.
func dropTornConfigurationTail(file *os.File, previous []byte) error {
	image, err := os.ReadFile(file.Name())
	if err != nil {
		return errConfiguration
	}
	if bytes.Equal(image, previous) {
		return nil
	}
	image = configurationWithoutStaleSuffix(image, previous)
	kept := intactConfiguration(image, previous)
	if !configurationHasRecord(kept) {
		return removeConfigurationFile(file.Name())
	}
	n, writeErr := writeKeptConfiguration(file, kept)
	if n < 0 {
		n = 0
	}
	if n > len(kept) {
		n = len(kept)
	}
	if writeErr != nil && n != len(kept) {
		// A short write is not the kept image. The bytes it did write can
		// cover the only intact copy of a later record, so the file is not
		// read back and the cleanup uses the image captured above.
		n = 0
	}
	return finishKeptConfiguration(file, image, kept, n)
}

// finishKeptConfiguration makes kept the durable image. Those bytes are synced
// before the file is shortened, including when they are already a prefix.
// Shortening first can persist an unacknowledged binding of the same width.
// A failed sync still removes the tail: leaving it reopens a spliced power.
// When the intact lines are not a prefix, they are published or blanked.
func finishKeptConfiguration(file *os.File, image, kept []byte, written int) error {
	prefix := bytes.HasPrefix(image, kept)
	landed := written == len(kept)
	if !landed && !prefix {
		if republishKeptConfiguration(filepath.Dir(file.Name()), file.Name(), kept, false) == nil {
			return nil
		}
		return blankUnkeptConfigurationLines(file, image, kept)
	}
	syncErr := syncExactRestoredConfiguration(file)
	if err := shortenRestoredConfiguration(file, int64(len(kept))); err != nil {
		return errConfiguration
	}
	if syncErr != nil || syncExactRestoredConfiguration(file) != nil {
		return errConfiguration
	}
	return nil
}

// blankUnkeptConfigurationLines puts image back with every torn line blanked.
// image was captured before the cleanup write. A short cleanup write can cover
// the only intact copy of a later record, and reading the file again would
// then miss that copy. Blank lines are not records. The repaired image is
// written from the start and synced.
func blankUnkeptConfigurationLines(file *os.File, image, kept []byte) error {
	image = repairedConfigurationHeader(image)
	spans, ok := unkeptConfigurationSpans(image, kept)
	if !ok {
		return errConfiguration
	}
	repaired := append([]byte(nil), image...)
	for _, span := range spans {
		end := span.offset + span.length
		if span.offset < 0 || span.length < 0 || end < span.offset || end > len(repaired) {
			return errConfiguration
		}
		blank := bytes.Repeat([]byte{' '}, span.length)
		copy(repaired[span.offset:], blank)
	}
	n, writeErr := writeBlankedConfiguration(file, repaired)
	if writeErr != nil || n != len(repaired) {
		return discardTornConfiguration(file.Name(), kept, repaired)
	}
	if err := syncExactRestoredConfiguration(file); err != nil {
		return errConfiguration
	}
	return nil
}

// publishKeptConfiguration writes the intact lines and commits the directory
// entry that names them. The file sync inside the restore is not enough: a
// crash before the parent directory is synced can restore the spliced file.
func publishKeptConfiguration(directory, path string, payload []byte, missing bool) error {
	if err := restoreConfiguration(directory, path, payload, missing); err != nil {
		return err
	}
	return syncParentDirectory(directory)
}

func syncParentDirectory(directory string) error {
	handle, err := os.Open(directory)
	if err != nil {
		return errConfiguration
	}
	info, err := handle.Stat()
	if err != nil || !info.IsDir() {
		_ = handle.Close()
		return errConfiguration
	}
	syncErr := syncDirectory(handle)
	closeErr := handle.Close()
	if syncErr != nil || closeErr != nil {
		return errConfiguration
	}
	return nil
}

// discardTornConfiguration installs the intact lines when blanking could not.
// Removing the file would drop an acknowledged binding. An empty kept image
// is removed so the next open can use the declared fallback.
func discardTornConfiguration(path string, kept, repaired []byte) error {
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errConfiguration
	}
	if err == nil && (bytes.Equal(current, kept) || bytes.Equal(current, repaired)) {
		return errConfiguration
	}
	if !configurationHasRecord(kept) {
		if removeConfigurationFile(path) != nil {
			return errConfiguration
		}
		_ = syncParentDirectory(filepath.Dir(path))
		return errConfiguration
	}
	file, openErr := os.OpenFile(path, os.O_WRONLY, 0)
	if openErr != nil {
		return errConfiguration
	}
	n, writeErr := file.WriteAt(kept, 0)
	shortErr := shortenRestoredConfiguration(file, int64(len(kept)))
	syncErr := syncExactRestoredConfiguration(file)
	closeErr := file.Close()
	if writeErr != nil || n != len(kept) || shortErr != nil || syncErr != nil || closeErr != nil {
		return errConfiguration
	}
	return errConfiguration
}

// configurationWithoutStaleSuffix drops a digit tail that extends the last token.
func configurationWithoutStaleSuffix(image, previous []byte) []byte {
	if len(previous) < 2 || previous[len(previous)-1] != '\n' || len(image) < len(previous) {
		return image
	}
	end := len(previous) - 1
	if !bytes.Equal(image[:end], previous[:end]) || image[end-1] == '\n' {
		return image
	}
	tail := image[end:]
	if tail[len(tail)-1] == '\n' {
		tail = tail[:len(tail)-1]
	}
	if len(tail) == 0 || bytes.IndexByte(tail, '\n') >= 0 {
		return image
	}
	for _, b := range tail {
		if b < '0' || b > '9' {
			return image
		}
	}
	return image[:end]
}

// repairedConfigurationHeader restores a header a one-byte rollback damaged.
func repairedConfigurationHeader(image []byte) []byte {
	line, _, _ := bytes.Cut(image, []byte{'\n'})
	header := []byte(configurationHeader)
	if len(line) != len(header) || bytes.Equal(line, header) {
		return image
	}
	differ := 0
	for i := range line {
		if line[i] != header[i] {
			differ++
		}
	}
	if differ != 1 && strings.TrimSpace(string(line)) != configurationHeader {
		return image
	}
	repaired := append([]byte(nil), image...)
	copy(repaired, header)
	return repaired
}

type configurationSpan struct {
	offset int
	length int
}

func unkeptConfigurationSpans(image, kept []byte) ([]configurationSpan, bool) {
	keptLines := configurationLines(kept)
	spans := make([]configurationSpan, 0)
	matched := 0
	offset := 0
	rest := image
	for len(rest) > 0 {
		line, remain, hasNewline := bytes.Cut(rest, []byte{'\n'})
		if matched < len(keptLines) && bytes.Equal(line, keptLines[matched]) {
			matched++
		} else if len(line) > 0 {
			spans = append(spans, configurationSpan{offset: offset, length: len(line)})
		}
		offset += len(line)
		if !hasNewline {
			break
		}
		offset++
		rest = remain
	}
	if matched != len(keptLines) {
		return nil, false
	}
	return spans, true
}

func removeConfigurationFile(path string) error {
	err := os.Remove(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errConfiguration
	}
	return nil
}

// intactConfiguration keeps acknowledged lines that still match the previous
// image. A binding whose power line is no longer intact is omitted with its
// later lines, so a spliced power is not reopened. An earlier impostor left
// when an inserted record shifts the file does not discard a later exact copy.
// Each binding field is kept once, so a repeated acknowledged line is not
// published again. A header Open accepts with different spacing is emitted in
// canonical form. A rollback that damages the header still publishes one, so
// the intact records are not opened without it.
func intactConfiguration(image, previous []byte) []byte {
	lines := configurationLines(image)
	torn := tornConfigurationBindings(lines, previous)
	seen := map[string]struct{}{}
	var kept []byte
	for _, line := range lines {
		if strings.TrimSpace(string(line)) == configurationHeader {
			if _, already := seen[configurationHeader]; already {
				continue
			}
			seen[configurationHeader] = struct{}{}
			kept = append(kept, configurationHeader...)
			kept = append(kept, '\n')
			continue
		}
		if !keepIntactConfigurationLine(line, previous, torn, seen) {
			continue
		}
		kept = append(kept, line...)
		kept = append(kept, '\n')
	}
	if configurationHasRecord(kept) && !bytes.HasPrefix(kept, []byte(configurationHeader+"\n")) {
		kept = append([]byte(configurationHeader+"\n"), kept...)
	}
	return kept
}

func keepIntactConfigurationLine(line, previous []byte, torn map[string]bool, seen map[string]struct{}) bool {
	if string(line) == configurationHeader {
		if _, already := seen[configurationHeader]; already {
			return false
		}
		seen[configurationHeader] = struct{}{}
		return true
	}
	binding, field, parsed := configurationField(line)
	if !parsed || torn[binding] || !lineAcknowledged(previous, line) {
		return false
	}
	key := binding + "\n" + field
	if _, already := seen[key]; already {
		return false
	}
	seen[key] = struct{}{}
	return true
}

// tornConfigurationBindings marks a binding whose acknowledged power line is
// not still a whole line. Later lines of that binding belong to the spliced
// record. A binding whose power line remains, including one copied further
// down by an insertion, is not torn.
func tornConfigurationBindings(lines [][]byte, previous []byte) map[string]bool {
	wanted := map[string]struct{}{}
	for _, line := range configurationLines(previous) {
		binding, field, parsed := configurationField(line)
		if parsed && field == "power" {
			wanted[binding] = struct{}{}
		}
	}
	found := map[string]bool{}
	for _, line := range lines {
		binding, field, parsed := configurationField(line)
		if parsed && field == "power" && lineAcknowledged(previous, line) {
			found[binding] = true
		}
	}
	torn := map[string]bool{}
	for binding := range wanted {
		if !found[binding] {
			torn[binding] = true
		}
	}
	return torn
}

func configurationField(line []byte) (string, string, bool) {
	fields := bytes.Fields(line)
	if len(fields) != 4 {
		return "", "", false
	}
	return string(fields[0]) + " " + string(fields[1]), string(fields[2]), true
}

// configurationLines returns the records in payload. A final record with no
// trailing newline is included: a rollback can stop before that byte, and a
// later read still accepts the record. The caller rejects a torn tail that is
// not the acknowledged record.
func configurationLines(payload []byte) [][]byte {
	var lines [][]byte
	rest := payload
	for len(rest) > 0 {
		line, remain, ok := bytes.Cut(rest, []byte{'\n'})
		if !ok {
			if len(line) > 0 {
				lines = append(lines, line)
			}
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

// lineAcknowledged reports whether line is an acknowledged configuration
// record. The same four fields are that record when only the spacing differs,
// or when the value spelling is one a later read accepts, including a leading
// sign and a final record that has no trailing newline. A different magnitude
// is a different record, so a spliced power value is not acknowledged.
func lineAcknowledged(previous, line []byte) bool {
	if len(bytes.Fields(line)) != 4 {
		return false
	}
	rest := previous
	for len(rest) > 0 {
		candidate, remain, found := bytes.Cut(rest, []byte{'\n'})
		if sameConfigurationRecord(candidate, line) {
			return true
		}
		if !found {
			break
		}
		rest = remain
	}
	return false
}

func sameConfigurationRecord(left, right []byte) bool {
	leftFields := bytes.Fields(left)
	rightFields := bytes.Fields(right)
	if len(leftFields) != 4 || len(rightFields) != 4 {
		return false
	}
	for i := range leftFields {
		if bytes.Equal(leftFields[i], rightFields[i]) {
			continue
		}
		if i == 3 && sameConfigurationValue(leftFields[i], rightFields[i]) {
			continue
		}
		return false
	}
	return true
}

// sameConfigurationValue reports whether both spellings are the value a later
// read accepts. Rendering omits a leading sign that the stored power can
// carry. The parsed value is the record, so a spliced magnitude still differs.
func sameConfigurationValue(left, right []byte) bool {
	leftValue, leftErr := strconv.ParseInt(string(left), 10, 64)
	rightValue, rightErr := strconv.ParseInt(string(right), 10, 64)
	if leftErr != nil || rightErr != nil || leftValue < 0 || rightValue < 0 {
		return false
	}
	return leftValue == rightValue
}

func recordBinding(line []byte) (string, bool) {
	binding, _, parsed := configurationField(line)
	return binding, parsed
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
