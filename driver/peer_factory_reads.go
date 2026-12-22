package driver

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	nativeReadTimeout      = 3 * time.Second
	maximumLiveWorkers     = 8
	maximumCollectionSize  = 16384
	activeSnapshotLife     = 5 * time.Minute
	droppedSnapshotLife    = 5 * time.Minute
	maximumActiveSnapshots = 32
	maximumDroppedRoots    = 256
	pseudonymContext       = "helianthus-eebus-mcp/public-pseudonym/v1"
)

type readBoundary struct {
	maskTier  string
	authScope string
}

type nativeReadSpec struct {
	method   string
	tool     string
	scope    string
	argument string
	evidence bool
}

var nativeReadSpecs = []nativeReadSpec{
	{method: "runtime_status_get", tool: "eebus_v1_runtime_status_get", scope: "runtime-status", evidence: true},
	{method: "services_list", tool: "eebus_v1_services_list", scope: "services", evidence: true},
	{method: "services_get", tool: "eebus_v1_services_get", scope: "service", argument: "id_digest", evidence: true},
	{method: "sessions_list", tool: "eebus_v1_sessions_list", scope: "sessions", evidence: true},
	{method: "sessions_get", tool: "eebus_v1_sessions_get", scope: "session", argument: "id_digest", evidence: true},
	{method: "topology_get", tool: "eebus_v1_topology_get", scope: "topology", evidence: true},
	{method: "snapshot_capture", tool: "eebus_v1_snapshot_capture", scope: "whole-root"},
	{method: "snapshot_drop", tool: "eebus_v1_snapshot_drop", scope: "whole-root", argument: "snapshot_ref"},
	{method: "pairing_status_get", tool: "eebus_v1_pairing_status_get", scope: "pairing-status", evidence: true},
}

type readContract struct {
	Name  string `json:"name"`
	Major int    `json:"major"`
	Minor int    `json:"minor"`
}

type readDegradation struct {
	Reason string `json:"reason"`
	Since  string `json:"since"`
}

type readRuntimeStatus struct {
	State       string           `json:"state"`
	Degradation *readDegradation `json:"degradation,omitempty"`
}

type readMeta struct {
	Contract      readContract      `json:"contract"`
	Tool          string            `json:"tool"`
	Scope         string            `json:"scope"`
	MaskTier      string            `json:"mask_tier"`
	AuthScope     string            `json:"auth_scope"`
	Mode          string            `json:"mode"`
	DataTimestamp string            `json:"data_timestamp"`
	DataHash      string            `json:"data_hash"`
	Runtime       readRuntimeStatus `json:"runtime"`
}

type readError struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	Retriable   bool   `json:"retriable"`
	SourceLayer string `json:"source_layer"`
}

type readEnvelope struct {
	Meta  readMeta   `json:"meta"`
	Data  any        `json:"data"`
	Error *readError `json:"error"`
}

type readHashView struct {
	Contract      readContract     `json:"contract"`
	Tool          string           `json:"tool"`
	Scope         string           `json:"scope"`
	MaskTier      string           `json:"mask_tier"`
	AuthScope     string           `json:"auth_scope"`
	Mode          string           `json:"mode"`
	DataTimestamp string           `json:"data_timestamp"`
	RuntimeState  string           `json:"runtime_state"`
	Degradation   *readDegradation `json:"degradation"`
	Data          any              `json:"data"`
	Error         *readError       `json:"error"`
}

type readServices struct {
	Services any `json:"services"`
}

type readSessions struct {
	Sessions any `json:"sessions"`
}

type readPairing struct {
	Pairing any `json:"pairing"`
}

type rawServiceRow struct {
	IDDigest        string                              `json:"id_digest"`
	SKI             string                              `json:"ski"`
	SHIPID          *string                             `json:"ship_id,omitempty"`
	Kind            eebusruntime.ServiceKindV1          `json:"kind"`
	Visible         bool                                `json:"visible"`
	Paired          bool                                `json:"paired"`
	Name            *string                             `json:"name,omitempty"`
	Identifier      *string                             `json:"identifier,omitempty"`
	Brand           *string                             `json:"brand,omitempty"`
	Type            *string                             `json:"type,omitempty"`
	Model           *string                             `json:"model,omitempty"`
	SecondaryDigest *string                             `json:"secondary_digest,omitempty"`
	Opaque          *[]eebusruntime.OpaqueObservationV1 `json:"opaque,omitempty"`
}

type rawSessionRow struct {
	IDDigest  string                              `json:"id_digest"`
	ID        string                              `json:"id"`
	RemoteSKI string                              `json:"remote_ski"`
	State     eebusruntime.ObservedSessionStateV1 `json:"state"`
	Since     time.Time                           `json:"since"`
	Opaque    *[]eebusruntime.OpaqueObservationV1 `json:"opaque,omitempty"`
}

type redactedTopology struct {
	Devices []eebusruntime.RedactedDeviceV1 `json:"devices"`
}

type rawTopology struct {
	Devices  []eebusruntime.DeviceV1            `json:"devices"`
	Entities []eebusruntime.EntityV1            `json:"entities"`
	Features []eebusruntime.FeatureV1           `json:"features"`
	UseCases []eebusruntime.UseCaseV1           `json:"use_cases"`
	Opaque   []eebusruntime.OpaqueObservationV1 `json:"opaque"`
}

type redactedMeta struct {
	Contract      string              `json:"contract"`
	Runtime       eebusraw.RedactedID `json:"runtime"`
	MaskTier      string              `json:"mask_tier"`
	CapturedAt    string              `json:"captured_at"`
	DataTimestamp string              `json:"data_timestamp"`
	DataHash      string              `json:"data_hash"`
}

type redactedSnapshot struct {
	Meta     redactedMeta                     `json:"meta"`
	Status   readRuntimeStatus                `json:"status"`
	Pairing  []eebusraw.PairingState          `json:"pairing"`
	Services []eebusruntime.RedactedServiceV1 `json:"services"`
	Sessions []eebusruntime.RedactedSessionV1 `json:"sessions"`
	Topology redactedTopology                 `json:"topology"`
}

type readProjection struct {
	redacted      redactedSnapshot
	raw           *eebusruntime.SnapshotV1
	runtime       readRuntimeStatus
	dataTimestamp string
	runtimeKey    string
	contentHash   string
	boundary      readBoundary
}

type evidenceRefs struct {
	RuntimeStatusRef string `json:"runtime_status_ref"`
	ServicesListRef  string `json:"services_list_ref"`
	ServicesGetRef   string `json:"services_get_ref"`
	SessionsListRef  string `json:"sessions_list_ref"`
	SessionsGetRef   string `json:"sessions_get_ref"`
	TopologyRef      string `json:"topology_ref"`
	PairingStatusRef string `json:"pairing_status_ref"`
}

type capturedRoot struct {
	SnapshotRef         string       `json:"snapshot_ref"`
	ExpiresAt           string       `json:"expires_at"`
	SnapshotContentHash string       `json:"snapshot_content_hash"`
	EvidenceRefs        evidenceRefs `json:"evidence_refs"`
	Snapshot            any          `json:"snapshot"`
}

type dropResult struct {
	Status string `json:"status,omitempty"`
}

type storedRoot struct {
	token      string
	projection readProjection
	deadline   time.Time
	dropped    bool
	references map[string]string
}

type nativeReads struct {
	now          func() time.Time
	random       io.Reader
	timeout      time.Duration
	pseudonymKey []byte
	workers      map[readBoundary]chan struct{}

	mu     sync.Mutex
	roots  map[string]*storedRoot
	tokens map[string]*storedRoot
}

func readContractIdentity() readContract {
	return readContract{Name: "helianthus-eebus-mcp", Major: 1}
}

func publicReads() readBoundary {
	return readBoundary{maskTier: "redacted", authScope: "eebus.public.read"}
}

func ownerReads() readBoundary {
	return readBoundary{maskTier: "raw", authScope: "eebus.raw.read"}
}

func newNativeReads(now func() time.Time, random io.Reader, timeout time.Duration) (*nativeReads, error) {
	reads := &nativeReads{
		now: now, random: random, timeout: timeout, pseudonymKey: make([]byte, sha256.Size),
		workers: map[readBoundary]chan struct{}{
			publicReads(): make(chan struct{}, maximumLiveWorkers),
			ownerReads():  make(chan struct{}, maximumLiveWorkers),
		},
		roots: map[string]*storedRoot{}, tokens: map[string]*storedRoot{},
	}
	if _, err := io.ReadFull(random, reads.pseudonymKey); err != nil {
		return nil, errors.New("eeBUS pseudonym key is unavailable")
	}
	return reads, nil
}

func (instance *peerInstance) nativeReads() (*nativeReads, eebusruntime.Runtime, error) {
	instance.mu.Lock()
	defer instance.mu.Unlock()
	if instance.reads == nil {
		reads, err := newNativeReads(time.Now, rand.Reader, nativeReadTimeout)
		if err != nil {
			return nil, nil, err
		}
		instance.reads = reads
	}
	return instance.reads, instance.runtime, nil
}

func (instance *peerInstance) nativeRead(spec nativeReadSpec) semdriver.NativeMethod {
	return func(ctx context.Context, raw []byte) ([]byte, error) {
		reads, runtime, err := instance.nativeReads()
		if err != nil {
			return nil, err
		}
		boundary := publicReads()
		if operatorCaller(ctx) {
			boundary = ownerReads()
		}
		envelope := reads.call(ctx, spec, raw, boundary, runtime)
		body, err := json.Marshal(envelope)
		if err != nil {
			envelope = reads.failure(spec, "live", reads.timestamp(), stoppedRuntime(), boundary, "contract_violation")
			body, _ = json.Marshal(envelope)
		}
		if envelope.Error != nil {
			return body, errors.New(envelope.Error.Code)
		}
		return body, nil
	}
}

func (reads *nativeReads) call(ctx context.Context, spec nativeReadSpec, raw []byte, boundary readBoundary, runtime eebusruntime.Runtime) readEnvelope {
	arguments, ok := decodeReadArguments(spec, raw)
	if !ok {
		return reads.failure(spec, "live", reads.timestamp(), stoppedRuntime(), boundary, "invalid_argument")
	}
	if spec.method == "snapshot_drop" {
		status, code := reads.drop(arguments["snapshot_ref"], boundary)
		if code != "" {
			return reads.failure(spec, "live", reads.timestamp(), stoppedRuntime(), boundary, code)
		}
		return reads.envelope(spec, "live", reads.timestamp(), stoppedRuntime(), boundary, dropResult{Status: status}, nil)
	}
	reference, exists := arguments["evidence_ref"]
	if !exists {
		return reads.live(ctx, spec, arguments["id_digest"], boundary, runtime)
	}
	projection, code := reads.lookup(reference, spec, boundary)
	timestamp, status := projection.dataTimestamp, projection.runtime
	if timestamp == "" {
		timestamp, status = reads.timestamp(), stoppedRuntime()
	}
	var data any
	if code == "" {
		data, code = projection.data(spec, arguments["id_digest"])
	}
	if code != "" {
		return reads.failure(spec, "evidence", timestamp, status, boundary, code)
	}
	return reads.envelope(spec, "evidence", timestamp, status, boundary, data, nil)
}

func decodeReadArguments(spec nativeReadSpec, raw []byte) (map[string]string, bool) {
	arguments := map[string]string{}
	if len(bytes.TrimSpace(raw)) != 0 && (jsonHasDuplicateKeys(raw) || decodeStrictJSON(raw, &arguments) != nil) {
		return nil, false
	}
	for key, value := range arguments {
		switch {
		case key == "id_digest" && spec.argument == key:
			if !canonicalToken(value) && !canonicalDigest(value) {
				return nil, false
			}
		case key == "evidence_ref" && spec.evidence, key == "snapshot_ref" && spec.argument == key:
			if !canonicalToken(value) {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	if spec.argument != "" {
		if _, exists := arguments[spec.argument]; !exists {
			return nil, false
		}
	}
	return arguments, true
}

func canonicalToken(value string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && base64.RawURLEncoding.EncodeToString(decoded) == value
}

func canonicalDigest(value string) bool {
	encoded, found := strings.CutPrefix(value, "sha256:")
	decoded, err := hex.DecodeString(encoded)
	return found && err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == encoded
}

func (reads *nativeReads) live(ctx context.Context, spec nativeReadSpec, digest string, boundary readBoundary, runtime eebusruntime.Runtime) readEnvelope {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, reads.timeout)
	defer cancel()
	timedOut := func() readEnvelope {
		return reads.failure(spec, "live", reads.timestamp(), stoppedRuntime(), boundary, "timeout")
	}
	workers := reads.workers[boundary]
	select {
	case workers <- struct{}{}:
	case <-ctx.Done():
		return timedOut()
	}
	if ctx.Err() != nil {
		<-workers
		return timedOut()
	}
	result := make(chan readEnvelope, 1)
	go func() {
		defer func() { <-workers }()
		result <- reads.buildLive(spec, digest, boundary, runtime)
	}()
	select {
	case envelope := <-result:
		return envelope
	case <-ctx.Done():
		return timedOut()
	}
}

func (reads *nativeReads) buildLive(spec nativeReadSpec, digest string, boundary readBoundary, runtime eebusruntime.Runtime) readEnvelope {
	projection, code := reads.project(runtime, boundary)
	if code != "" {
		return reads.failure(spec, "live", reads.timestamp(), stoppedRuntime(), boundary, code)
	}
	var data any
	if spec.method == "snapshot_capture" {
		data, code = reads.capture(projection)
	} else {
		data, code = projection.data(spec, digest)
	}
	if code != "" {
		return reads.failure(spec, "live", projection.dataTimestamp, projection.runtime, boundary, code)
	}
	return reads.envelope(spec, "live", projection.dataTimestamp, projection.runtime, boundary, data, nil)
}

func (reads *nativeReads) project(runtime eebusruntime.Runtime, boundary readBoundary) (readProjection, string) {
	if runtime == nil {
		return readProjection{}, "backend_unavailable"
	}
	source, err := runtime.Snapshot()
	if errors.Is(err, context.DeadlineExceeded) {
		return readProjection{}, "timeout"
	}
	if err != nil {
		return readProjection{}, "backend_unavailable"
	}
	for _, length := range []int{
		len(source.Pairing), len(source.Services), len(source.Sessions), len(source.Devices),
		len(source.Entities), len(source.Features), len(source.UseCases), len(source.Opaque),
	} {
		if length > maximumCollectionSize {
			return readProjection{}, "contract_violation"
		}
	}
	if source.Validate() != nil {
		return readProjection{}, "contract_violation"
	}
	source = source.Clone()
	projection := readProjection{
		runtime: projectRuntimeStatus(source.Status), dataTimestamp: readTimestamp(source.Meta.DataTimestamp),
		runtimeKey:  string(source.Meta.Runtime.Kind) + "\x00" + source.Meta.Runtime.Digest,
		contentHash: source.Meta.DataHash, boundary: boundary,
	}
	if boundary == ownerReads() {
		projection.raw = &source
		return projection, ""
	}
	redacted, err := eebusruntime.BuildRedactedSnapshotV1(source)
	if err != nil {
		return readProjection{}, "contract_violation"
	}
	if projection.redacted, err = reads.pseudonymize(redacted, projection.runtime); err != nil {
		return readProjection{}, "contract_violation"
	}
	projection.contentHash = projection.redacted.Meta.DataHash
	return projection, ""
}

func (reads *nativeReads) pseudonymize(source eebusruntime.RedactedSnapshotV1, status readRuntimeStatus) (redactedSnapshot, error) {
	var failure error
	key := func(domain string, id *eebusraw.RedactedID) {
		keyed, err := reads.pseudonym(domain, *id)
		failure = errors.Join(failure, err)
		*id = keyed
	}
	key("runtime", &source.Meta.Runtime)
	services := slices.Clone(source.Services)
	for index := range services {
		key("service", &services[index].ID)
	}
	sessions := slices.Clone(source.Sessions)
	for index := range sessions {
		key("session", &sessions[index].ID)
		key("session-remote", &sessions[index].Remote)
	}
	devices := slices.Clone(source.Devices)
	for index := range devices {
		device := &devices[index]
		key("device", &device.ID)
		device.Entities = append([]eebusruntime.RedactedEntityV1(nil), device.Entities...)
		for entityIndex := range device.Entities {
			entity := &device.Entities[entityIndex]
			key("entity", &entity.ID)
			entity.Features = append([]eebusruntime.RedactedFeatureV1(nil), entity.Features...)
			for featureIndex := range entity.Features {
				key("feature", &entity.Features[featureIndex].ID)
			}
			sortByDigest(entity.Features, func(row eebusruntime.RedactedFeatureV1) string { return row.ID.Digest })
		}
		sortByDigest(device.Entities, func(row eebusruntime.RedactedEntityV1) string { return row.ID.Digest })
		device.UseCaseClaims = append([]eebusruntime.RedactedUseCaseV1(nil), device.UseCaseClaims...)
		for claimIndex := range device.UseCaseClaims {
			key("usecase", &device.UseCaseClaims[claimIndex].ID)
		}
		sortByDigest(device.UseCaseClaims, func(row eebusruntime.RedactedUseCaseV1) string { return row.ID.Digest })
	}
	if failure != nil {
		return redactedSnapshot{}, failure
	}
	sortByDigest(services, func(row eebusruntime.RedactedServiceV1) string { return row.ID.Digest })
	sortByDigest(sessions, func(row eebusruntime.RedactedSessionV1) string { return row.ID.Digest })
	sortByDigest(devices, func(row eebusruntime.RedactedDeviceV1) string { return row.ID.Digest })
	result := redactedSnapshot{
		Meta: redactedMeta{
			Contract: source.Meta.Contract, Runtime: source.Meta.Runtime, MaskTier: string(source.Meta.MaskTier),
			CapturedAt: readTimestamp(source.Meta.CapturedAt), DataTimestamp: readTimestamp(source.Meta.DataTimestamp),
		},
		Status: status, Pairing: append([]eebusraw.PairingState(nil), source.Pairing...),
		Services: emptyRows(services), Sessions: emptyRows(sessions), Topology: redactedTopology{Devices: emptyRows(devices)},
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return redactedSnapshot{}, errors.New("encode redacted snapshot")
	}
	_, result.Meta.DataHash, err = canonicalJSONHash(encoded, []string{"meta", "captured_at"}, []string{"meta", "data_hash"})
	return result, err
}

func (reads *nativeReads) pseudonym(domain string, source eebusraw.RedactedID) (eebusraw.RedactedID, error) {
	if source.Digest == "" || source.Validate() != nil {
		return eebusraw.RedactedID{}, errors.New("redacted identity is invalid")
	}
	mac := hmac.New(sha256.New, reads.pseudonymKey)
	_, _ = mac.Write([]byte(strings.Join([]string{pseudonymContext, domain, string(source.Kind), source.Digest}, "\x00")))
	source.Digest = "sha256:" + hex.EncodeToString(mac.Sum(nil))
	return source, nil
}

func sortByDigest[T any](rows []T, digest func(T) string) {
	slices.SortStableFunc(rows, func(left, right T) int { return strings.Compare(digest(left), digest(right)) })
}

func emptyRows[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}

func projectRuntimeStatus(source eebusruntime.RuntimeObservationV1) readRuntimeStatus {
	result := readRuntimeStatus{State: string(source.State)}
	if source.Degradation != nil {
		result.Degradation = &readDegradation{
			Reason: string(source.Degradation.Reason), Since: readTimestamp(source.Degradation.Since),
		}
	}
	return result
}

func (projection readProjection) data(spec nativeReadSpec, digest string) (any, string) {
	if spec.method == "runtime_status_get" {
		return projection.runtime, ""
	}
	if projection.raw != nil {
		return rawReadData(spec, projection.raw, digest)
	}
	redacted := projection.redacted
	switch spec.method {
	case "services_list":
		return readServices{Services: redacted.Services}, ""
	case "services_get":
		return findRow(redacted.Services, digest, func(row eebusruntime.RedactedServiceV1) string { return row.ID.Digest })
	case "sessions_list":
		return readSessions{Sessions: redacted.Sessions}, ""
	case "sessions_get":
		return findRow(redacted.Sessions, digest, func(row eebusruntime.RedactedSessionV1) string { return row.ID.Digest })
	case "topology_get":
		return redacted.Topology, ""
	case "pairing_status_get":
		return readPairing{Pairing: redacted.Pairing}, ""
	default:
		return nil, "contract_violation"
	}
}

func rawReadData(spec nativeReadSpec, source *eebusruntime.SnapshotV1, digest string) (any, string) {
	switch spec.method {
	case "services_list":
		return readServices{Services: rawServiceRows(source.Services)}, ""
	case "services_get":
		return findRow(rawServiceRows(source.Services), digest, func(row rawServiceRow) string { return row.IDDigest })
	case "sessions_list":
		return readSessions{Sessions: rawSessionRows(source.Sessions)}, ""
	case "sessions_get":
		return findRow(rawSessionRows(source.Sessions), digest, func(row rawSessionRow) string { return row.IDDigest })
	case "topology_get":
		return rawTopology{
			Devices: source.Devices, Entities: source.Entities, Features: source.Features,
			UseCases: source.UseCases, Opaque: source.Opaque,
		}, ""
	case "pairing_status_get":
		return readPairing{Pairing: source.Pairing}, ""
	default:
		return nil, "contract_violation"
	}
}

func findRow[T any](rows []T, digest string, identify func(T) string) (any, string) {
	for _, row := range rows {
		if identify(row) == digest {
			return row, ""
		}
	}
	return nil, "not_found"
}

func rawServiceRows(services []eebusruntime.ServiceV1) []rawServiceRow {
	result := make([]rawServiceRow, len(services))
	for index, service := range services {
		result[index] = rawServiceRow{
			IDDigest: rawIdentityDigest(service.SKI, optionalText(service.SHIPID), optionalText(service.Identifier), string(service.Kind)),
			SKI:      service.SKI, SHIPID: service.SHIPID, Kind: service.Kind,
			Visible: service.Visible, Paired: service.Paired, Name: service.Name,
			Identifier: service.Identifier, Brand: service.Brand, Type: service.Type,
			Model: service.Model, SecondaryDigest: service.SecondaryDigest, Opaque: service.Opaque,
		}
	}
	return result
}

func rawSessionRows(sessions []eebusruntime.SessionV1) []rawSessionRow {
	result := make([]rawSessionRow, len(sessions))
	for index, session := range sessions {
		result[index] = rawSessionRow{
			IDDigest: rawIdentityDigest(session.ID), ID: session.ID, RemoteSKI: session.RemoteSKI,
			State: session.State, Since: session.Since, Opaque: session.Opaque,
		}
	}
	return result
}

func rawIdentityDigest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func optionalText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (reads *nativeReads) capture(projection readProjection) (any, string) {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	now := reads.now()
	reads.purgeLocked(now)
	if reads.countLocked(projection.boundary, false) >= maximumActiveSnapshots {
		return nil, "quota_exceeded"
	}
	root := &storedRoot{projection: projection, deadline: now.Add(activeSnapshotLife), references: map[string]string{}}
	issued := map[string]string{}
	for _, spec := range nativeReadSpecs {
		if spec.method == "snapshot_drop" {
			continue
		}
		token, err := reads.mintLocked(root.references)
		if err != nil {
			return nil, "contract_violation"
		}
		root.references[token] = spec.method
		issued[spec.method] = token
	}
	root.token = issued["snapshot_capture"]
	reads.roots[root.token] = root
	for token := range root.references {
		reads.tokens[token] = root
	}
	captured := capturedRoot{
		SnapshotRef: root.token, ExpiresAt: readTimestamp(root.deadline), SnapshotContentHash: projection.contentHash,
		EvidenceRefs: evidenceRefs{
			RuntimeStatusRef: issued["runtime_status_get"],
			ServicesListRef:  issued["services_list"], ServicesGetRef: issued["services_get"],
			SessionsListRef: issued["sessions_list"], SessionsGetRef: issued["sessions_get"],
			TopologyRef: issued["topology_get"], PairingStatusRef: issued["pairing_status_get"],
		},
		Snapshot: projection.redacted,
	}
	if projection.raw != nil {
		captured.Snapshot = projection.raw.Clone()
	}
	return captured, ""
}

func (reads *nativeReads) lookup(token string, spec nativeReadSpec, boundary readBoundary) (readProjection, string) {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	reads.purgeLocked(reads.now())
	root := reads.tokens[token]
	if root == nil {
		return readProjection{}, "not_found"
	}
	status := readProjection{runtime: root.projection.runtime, dataTimestamp: root.projection.dataTimestamp}
	if root.projection.boundary != boundary || root.projection.runtimeKey == "" || root.references[token] != spec.method {
		return status, "permission_denied"
	}
	if root.dropped {
		return status, "snapshot_gone"
	}
	return root.projection, ""
}

func (reads *nativeReads) drop(token string, boundary readBoundary) (string, string) {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	now := reads.now()
	reads.purgeLocked(now)
	root := reads.tokens[token]
	if root == nil {
		return "already_gone", ""
	}
	if root.projection.boundary != boundary || root.projection.runtimeKey == "" {
		return "", "permission_denied"
	}
	if root.dropped || root.token != token {
		return "already_gone", ""
	}
	reads.retireLocked(root, now)
	reads.boundDroppedLocked()
	return "dropped", ""
}

func (reads *nativeReads) countLocked(boundary readBoundary, dropped bool) int {
	count := 0
	for _, root := range reads.roots {
		if root.projection.boundary == boundary && root.dropped == dropped {
			count++
		}
	}
	return count
}

func (reads *nativeReads) mintLocked(reserved map[string]string) (string, error) {
	for range 1024 {
		token, err := randomToken(reads.random)
		if err != nil {
			return "", err
		}
		if _, exists := reserved[token]; !exists && reads.tokens[token] == nil {
			return token, nil
		}
	}
	return "", errors.New("reference entropy repeated")
}

func (reads *nativeReads) purgeLocked(now time.Time) {
	for _, root := range reads.roots {
		if now.Before(root.deadline) {
			continue
		}
		if root.dropped {
			reads.forgetLocked(root)
		} else {
			reads.retireLocked(root, now)
		}
	}
	reads.boundDroppedLocked()
}

func (reads *nativeReads) retireLocked(root *storedRoot, now time.Time) {
	root.dropped = true
	root.deadline = now.Add(droppedSnapshotLife)
	root.projection.raw = nil
	root.projection.redacted = redactedSnapshot{}
}

func (reads *nativeReads) forgetLocked(root *storedRoot) {
	delete(reads.roots, root.token)
	for token := range root.references {
		delete(reads.tokens, token)
	}
}

func (reads *nativeReads) boundDroppedLocked() {
	for boundary := range reads.workers {
		for reads.countLocked(boundary, true) > maximumDroppedRoots {
			var oldest *storedRoot
			for _, root := range reads.roots {
				if !root.dropped || root.projection.boundary != boundary {
					continue
				}
				if oldest == nil || root.deadline.Before(oldest.deadline) ||
					root.deadline.Equal(oldest.deadline) && rootBytesLess(root, oldest) {
					oldest = root
				}
			}
			reads.forgetLocked(oldest)
		}
	}
}

func rootBytesLess(left, right *storedRoot) bool {
	leftBytes, _ := base64.RawURLEncoding.DecodeString(left.token)
	rightBytes, _ := base64.RawURLEncoding.DecodeString(right.token)
	return bytes.Compare(leftBytes, rightBytes) < 0
}

func (reads *nativeReads) failure(spec nativeReadSpec, mode, timestamp string, status readRuntimeStatus, boundary readBoundary, code string) readEnvelope {
	return reads.envelope(spec, mode, timestamp, status, boundary, nil, publicReadError(code))
}

func (reads *nativeReads) envelope(spec nativeReadSpec, mode, timestamp string, status readRuntimeStatus, boundary readBoundary, data any, failure *readError) readEnvelope {
	hash, err := readEnvelopeHash(spec, mode, timestamp, status, boundary, data, failure)
	if err != nil {
		data, failure = nil, publicReadError("contract_violation")
		hash, _ = readEnvelopeHash(spec, mode, timestamp, status, boundary, nil, failure)
	}
	return readEnvelope{
		Meta: readMeta{
			Contract: readContractIdentity(), Tool: spec.tool, Scope: spec.scope,
			MaskTier: boundary.maskTier, AuthScope: boundary.authScope, Mode: mode,
			DataTimestamp: timestamp, DataHash: hash, Runtime: status,
		},
		Data: data, Error: failure,
	}
}

func readEnvelopeHash(spec nativeReadSpec, mode, timestamp string, status readRuntimeStatus, boundary readBoundary, data any, failure *readError) (string, error) {
	encoded, err := json.Marshal(readHashView{
		Contract: readContractIdentity(), Tool: spec.tool, Scope: spec.scope,
		MaskTier: boundary.maskTier, AuthScope: boundary.authScope, Mode: mode, DataTimestamp: timestamp,
		RuntimeState: status.State, Degradation: status.Degradation, Data: data, Error: failure,
	})
	if err != nil {
		return "", err
	}
	var exclusions [][]string
	if spec.method == "snapshot_capture" {
		exclusions = [][]string{
			{"data", "snapshot_ref"}, {"data", "expires_at"}, {"data", "evidence_refs"},
			{"data", "snapshot", "meta", "captured_at"},
		}
	}
	_, hash, err := canonicalJSONHash(encoded, exclusions...)
	return hash, err
}

func (reads *nativeReads) timestamp() string { return readTimestamp(reads.now()) }

func readTimestamp(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }

func stoppedRuntime() readRuntimeStatus { return readRuntimeStatus{State: "stopped"} }

func publicReadError(code string) *readError {
	failure := readError{Code: code, SourceLayer: "mcp"}
	switch code {
	case "invalid_argument":
		failure.Message = "invalid argument"
	case "not_found":
		failure.Message = "not found"
	case "permission_denied":
		failure.Message, failure.SourceLayer = "permission denied", "policy"
	case "backend_unavailable":
		failure.Message, failure.Retriable, failure.SourceLayer = "eeBUS runtime unavailable", true, "eebusruntime"
	case "timeout":
		failure.Message, failure.Retriable, failure.SourceLayer = "eeBUS runtime request timed out", true, "eebusruntime"
	case "snapshot_gone":
		failure.Message, failure.SourceLayer = "snapshot no longer available", "snapshot-store"
	case "quota_exceeded":
		failure.Message, failure.Retriable, failure.SourceLayer = "snapshot quota exceeded", true, "snapshot-store"
	default:
		failure.Code, failure.Message = "contract_violation", "eeBUS MCP contract violation"
	}
	return &failure
}
