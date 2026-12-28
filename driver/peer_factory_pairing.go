package driver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type pairingState struct {
	mu         sync.Mutex
	records    []pairingSource
	selections map[string]eebusruntime.SelectionHandleV1
	stopped    map[string]struct{}
	seq        uint64
	terminal   *eebusruntime.ActiveActionV1

	nodesMu        sync.Mutex
	nodeActivation *peerMonitoring
	nodes          map[string]struct{}
}

const producerPriority int32 = 3

type pairingSource struct {
	ski          string
	element      semdriver.Element
	path         string
	priority     int32
	generation   uint64
	value        string
	at           time.Time
	availability string
	stopped      bool
	declared     bool
	declaring    bool
}

type pairingRemote struct {
	SKI          string `json:"ski"`
	ShipState    string `json:"ship_state"`
	PairingState string `json:"pairing_state"`
}

type pairingSourceView struct {
	SKI           string `json:"ski"`
	Path          string `json:"path"`
	Priority      int32  `json:"priority"`
	Generation    uint64 `json:"generation"`
	Value         string `json:"value"`
	ObservedAt    string `json:"observed_at,omitempty"`
	Availability  string `json:"availability"`
	Stopped       bool   `json:"stopped"`
	Declared      bool   `json:"declared"`
	Authoritative bool   `json:"authoritative"`
}

func (instance *peerInstance) onSource(ctx context.Context, notice eebusfacade.RemoteSourceNotice) {
	switch notice.Kind {
	case eebusfacade.RemoteSourceValue:
		if notice.Generation == 0 || notice.Value == "" || notice.Value == "null" {
			return
		}
		priority := notice.Priority
		if priority == 0 {
			priority = producerPriority
		}
		ski := normalizeSKI(notice.SKI)
		path := notice.Path
		if path == "" {
			path = instance.defaultPath(ski, notice.Generation)
		}
		if err := instance.recordPairedValue(ctx, ski, semdriver.Element{}, priority, notice.Generation, notice.Value, notice.ObservedAt, path); err != nil {
			logPairedValueError(ski, path, err)
		}
	case eebusfacade.RemoteSourceGenerationStopped:
		instance.stopGeneration(notice.SKI, notice.Generation)
	}
}

func (instance *peerInstance) onTransport(kind, ski string) {
	if kind == eebusfacade.RemoteTransportRemotesChanged {
		instance.publishTransportReady()
		return
	}
	ski = normalizeSKI(ski)
	if ski == "" {
		return
	}
	instance.updateTransportAvailability(kind, ski)
	if kind == eebusfacade.RemoteTransportConnected {
		instance.publishTransportReady()
	}
}

func (instance *peerInstance) publishTransportReady() {
	if err := instance.publishReady(context.Background()); err != nil {
		slog.Warn("eeBUS paired source declaration failed")
	}
}

func (instance *peerInstance) updateTransportAvailability(kind, ski string) {
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	for index := range instance.pairing.records {
		record := &instance.pairing.records[index]
		if record.ski != ski || record.availability == "withdrawn" {
			continue
		}
		switch kind {
		case eebusfacade.RemoteTransportDisconnected:
			record.availability = "stale"
		case eebusfacade.RemoteTransportConnected:
			if !record.stopped {
				record.availability = "available"
			}
		}
	}
}

func (instance *peerInstance) registerPairingNamespace(session semdriver.Session) error {
	native := session.Native()
	if native == nil {
		return errors.New("native registry is unavailable")
	}
	root := native.Root()
	if err := instance.registerPairingMethods(native, root); err != nil {
		return err
	}
	if err := instance.registerPairingMembers(native, root); err != nil {
		return err
	}
	if err := instance.registerPairingView(native, root); err != nil {
		return err
	}
	_, err := instance.pairingRowsWithNodes()
	return err
}

func (instance *peerInstance) registerPairingMethods(native semdriver.NativeRegistry, root semdriver.NodeRef) error {
	methods := []struct {
		local string
		call  semdriver.NativeMethod
	}{
		{"open_pairing_window", instance.pairingMutation("open_pairing_window", instance.openPairingWindow)},
		{"close_pairing_window", instance.pairingMutation("close_pairing_window", instance.closePairingWindow)},
		{"select", instance.pairingMutation("select_observation", instance.selectRemote)},
		{"connect", instance.connectMutation(false)},
		{"connect_with_pin", instance.connectMutation(true)},
		{"confirm", instance.pairingMutation("confirm_candidate", instance.confirmRemote)},
		{"cancel", instance.pairingMutation("cancel_candidate", instance.cancelRemote)},
		{"retry_trusted", instance.pairingMutation("retry_trusted_partner", instance.retryTrusted)},
		{"untrust", instance.pairingMutation("untrust_partner", instance.untrustRemote)},
		{"status", instance.operatorStatus},
		{"partners", instance.operatorPartners},
		{"spine", instance.operatorSpine},
	}
	for _, read := range nativeReadSpecs {
		methods = append(methods, struct {
			local string
			call  semdriver.NativeMethod
		}{read.method, instance.nativeRead(read)})
	}
	for _, command := range rawCommandSpecs {
		methods = append(methods, struct {
			local string
			call  semdriver.NativeMethod
		}{command.method, instance.rawCommand(command)})
	}
	for _, method := range methods {
		if err := native.Method(root, pairingMethodSpec(method.local), method.call); err != nil {
			return err
		}
	}
	return nil
}

func (instance *peerInstance) registerPairingMembers(native semdriver.NativeRegistry, root semdriver.NodeRef) error {
	readers := []struct {
		local string
		read  semdriver.NativeReader
	}{
		{"remotes", instance.readRemotes},
		{"sources", instance.readSources},
	}
	for _, reader := range readers {
		if err := native.ReadMember(root, pairingMemberSpec(reader.local), reader.read); err != nil {
			return err
		}
	}
	return native.ReadMember(root, semdriver.MemberSpec{
		Local: "pairing_status", Schema: "eebus.pairing", Mode: "read", Scope: "instance",
	}, instance.readPairingStatus)
}

func (instance *peerInstance) registerPairingView(native semdriver.NativeRegistry, root semdriver.NodeRef) error {
	return native.View(semdriver.ViewSpec{
		Root: "remotes",
		Records: []semdriver.ViewRecord{{
			Name: "remotes",
			Fields: []semdriver.ViewField{
				{Name: "remotes", Type: semdriver.ViewType{Name: "string"}, Member: pairingMemberKey(semdriver.NamespaceID(Kind), instance.key, semdriver.NodeID(root.ID), "remotes")},
				{Name: "sources", Type: semdriver.ViewType{Name: "string"}, Member: pairingMemberKey(semdriver.NamespaceID(Kind), instance.key, semdriver.NodeID(root.ID), "sources")},
			},
		}},
	})
}

func (instance *peerInstance) recordRead(ctx context.Context, data eebusraw.FeatureDataGetDataV1) {
	for _, result := range data.Results {
		if result.Runtime.ConnectionGeneration == 0 || strings.TrimSpace(result.Target.RemoteSKI) == "" {
			continue
		}
		encoded, err := json.Marshal(result.Value)
		if err != nil || len(encoded) == 0 || string(encoded) == "null" {
			continue
		}
		at := result.DataTimestamp
		if at.IsZero() {
			at = result.ReceivedAt
		}
		ski := normalizeSKI(result.Target.RemoteSKI)
		path := instance.defaultPath(ski, result.Runtime.ConnectionGeneration)
		if err := instance.recordPairedValue(ctx, ski, semdriver.Element{}, producerPriority, result.Runtime.ConnectionGeneration, string(encoded), at, path); err != nil {
			logPairedValueError(ski, path, err)
		}
	}
}

func (instance *peerInstance) readRemotes(context.Context) ([]byte, error) {
	rows, err := instance.remoteRows()
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []pairingRemote{}
	}
	return json.Marshal(rows)
}

func (instance *peerInstance) readSources(context.Context) ([]byte, error) {
	views := instance.sourceViews()
	if views == nil {
		views = []pairingSourceView{}
	}
	return json.Marshal(views)
}

func (instance *peerInstance) readRemoteField(ski, local string) ([]byte, error) {
	ski = normalizeSKI(ski)
	rows, err := instance.remoteRows()
	if err != nil {
		return nil, err
	}
	row := pairingRemote{}
	for _, candidate := range rows {
		if candidate.SKI == ski {
			row = candidate
			break
		}
	}
	record, _ := instance.sourceForSKI(ski)
	switch local {
	case "ski":
		return json.Marshal(ski)
	case "ship_state":
		return json.Marshal(row.ShipState)
	case "pairing_state":
		return json.Marshal(row.PairingState)
	case "last_value":
		return json.Marshal(record.value)
	case "observed_at":
		return json.Marshal(observedAt(record.at))
	default:
		return nil, errors.New("remote member is unknown")
	}
}

func (instance *peerInstance) remoteReader(ski, local string) semdriver.NativeReader {
	return func(context.Context) ([]byte, error) {
		return instance.readRemoteField(ski, local)
	}
}

func (instance *peerInstance) ensureRemoteNode(ski string) error {
	ski = normalizeSKI(ski)
	if ski == "" {
		return nil
	}
	instance.pairing.nodesMu.Lock()
	defer instance.pairing.nodesMu.Unlock()
	instance.mu.Lock()
	session, activation := instance.session, instance.monitoring
	instance.mu.Unlock()
	if session == nil {
		return errors.New("native registry is unavailable")
	}
	if instance.pairing.nodeActivation != activation {
		instance.pairing.nodeActivation = activation
		instance.pairing.nodes = nil
	}
	if _, ok := instance.pairing.nodes[ski]; ok {
		return nil
	}
	native := session.Native()
	if native == nil {
		return errors.New("native registry is unavailable")
	}
	root := native.Root()
	ref, err := native.Node(semdriver.NodeSpec{
		Parent:   &root,
		Kind:     "resource.remote",
		Local:    semdriver.NodeID(ski),
		Contract: "eebus.remote",
	})
	if err != nil {
		return err
	}
	for _, local := range []string{"ski", "ship_state", "pairing_state", "last_value", "observed_at"} {
		if err := native.ReadMember(ref, pairingMemberSpec(local), instance.remoteReader(ski, local)); err != nil {
			return err
		}
	}
	if instance.pairing.nodes == nil {
		instance.pairing.nodes = map[string]struct{}{}
	}
	instance.pairing.nodes[ski] = struct{}{}
	return nil
}

func (instance *peerInstance) recordPairedValue(ctx context.Context, ski string, element semdriver.Element, priority int32, generation uint64, value string, at time.Time, path string) error {
	ski = normalizeSKI(ski)
	if ski == "" {
		return errors.New("remote ski is empty")
	}
	if element.Subject.Bridge == "" && element.Subject.ID == "" && element.Key.FactID == "" {
		element = instance.defaultElement(ski)
	}
	if path == "" {
		path = instance.defaultPath(ski, generation)
	}
	instance.pairing.mu.Lock()
	if _, stopped := instance.pairing.stopped[generationKey(ski, generation)]; stopped {
		instance.pairing.mu.Unlock()
		return nil
	}
	if current := instance.pairing.byPath(path); current != nil {
		if current.availability == "withdrawn" {
			instance.pairing.mu.Unlock()
			return errors.New("source is withdrawn")
		}
		if current.stopped && current.generation == generation {
			instance.pairing.mu.Unlock()
			return nil
		}
		current.ski = ski
		current.element = element
		current.priority = priority
		current.generation = generation
		current.value = value
		current.at = at
		if current.availability == "" {
			current.availability = "available"
		}
		instance.pairing.mu.Unlock()
		return instance.publishReady(ctx)
	}
	instance.pairing.records = append(instance.pairing.records, pairingSource{
		ski: ski, element: element, path: path, priority: priority, generation: generation,
		value: value, at: at, availability: "available",
	})
	instance.pairing.mu.Unlock()
	return instance.publishReady(ctx)
}

func (instance *peerInstance) stopGeneration(ski string, generation uint64) {
	ski = normalizeSKI(ski)
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	if instance.pairing.stopped == nil {
		instance.pairing.stopped = map[string]struct{}{}
	}
	instance.pairing.stopped[generationKey(ski, generation)] = struct{}{}
	for index := range instance.pairing.records {
		record := &instance.pairing.records[index]
		if record.ski == ski && record.generation == generation && record.availability != "withdrawn" {
			record.stopped = true
			record.availability = "stale"
		}
	}
}

func (instance *peerInstance) withdrawRemote(ski string) {
	ski = normalizeSKI(ski)
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	for index := range instance.pairing.records {
		record := &instance.pairing.records[index]
		if record.ski == ski {
			record.availability = "withdrawn"
		}
	}
}

func (instance *peerInstance) authoritative(element semdriver.Element) (pairingSource, bool) {
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	return instance.pairing.authoritative(element)
}

func (instance *peerInstance) sourceForSKI(ski string) (pairingSource, bool) {
	ski = normalizeSKI(ski)
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	found := pairingSource{}
	ok := false
	for _, record := range instance.pairing.records {
		if record.ski != ski || record.availability == "withdrawn" {
			continue
		}
		if !ok || record.priority > found.priority {
			found = record
			ok = true
		}
	}
	return found, ok
}

func (instance *peerInstance) sourceViews() []pairingSourceView {
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	views := make([]pairingSourceView, 0, len(instance.pairing.records))
	for _, record := range instance.pairing.records {
		winner, won := instance.pairing.authoritative(record.element)
		views = append(views, pairingSourceView{
			SKI: record.ski, Path: record.path, Priority: record.priority, Generation: record.generation,
			Value: record.value, ObservedAt: observedAt(record.at), Availability: record.availability,
			Stopped: record.stopped, Declared: record.declared, Authoritative: won && winner.path == record.path,
		})
	}
	return views
}

func (state *pairingState) authoritative(element semdriver.Element) (pairingSource, bool) {
	found := pairingSource{}
	ok := false
	for _, record := range state.records {
		if record.availability == "withdrawn" || !pairingElementEqual(record.element, element) {
			continue
		}
		if !ok || record.priority > found.priority {
			found = record
			ok = true
		}
	}
	return found, ok
}

func (state *pairingState) byPath(path string) *pairingSource {
	for index := range state.records {
		if state.records[index].path == path {
			return &state.records[index]
		}
	}
	return nil
}

func (instance *peerInstance) pairingRowsWithNodes() ([]pairingRemote, error) {
	rows, err := instance.remoteRows()
	if err != nil {
		return nil, err
	}
	registered := rows[:0]
	for _, row := range rows {
		if nodeErr := instance.ensureRemoteNode(row.SKI); nodeErr != nil {
			if err == nil {
				err = nodeErr
			}
			continue
		}
		registered = append(registered, row)
	}
	return registered, err
}

func (instance *peerInstance) publishReady(ctx context.Context) error {
	instance.mu.Lock()
	hasSession := instance.session != nil
	instance.mu.Unlock()
	if !hasSession {
		return nil
	}
	rows, err := instance.pairingRowsWithNodes()
	firstErr := err
	paired := map[string]bool{}
	for _, row := range rows {
		paired[row.SKI] = row.PairingState == string(eebusraw.PairingStatePaired)
	}
	instance.pairing.mu.Lock()
	count := len(instance.pairing.records)
	instance.pairing.mu.Unlock()
	for index := range count {
		instance.pairing.mu.Lock()
		record := instance.pairing.records[index]
		if record.declared || record.declaring || record.availability == "withdrawn" || record.value == "" || !paired[record.ski] {
			instance.pairing.mu.Unlock()
			continue
		}
		instance.pairing.records[index].declaring = true
		instance.pairing.mu.Unlock()

		err := instance.declareSource(ctx, record)
		instance.pairing.mu.Lock()
		instance.pairing.records[index].declaring = false
		instance.pairing.records[index].declared = err == nil
		instance.pairing.mu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = &pairingSourceDeclarationError{cause: err}
		}
	}
	return firstErr
}

func (instance *peerInstance) remoteRows() ([]pairingRemote, error) {
	instance.mu.Lock()
	runtime := instance.runtime
	instance.mu.Unlock()
	if runtime == nil {
		return nil, errors.New("runtime is unavailable")
	}
	snapshot, err := runtime.Snapshot()
	if err != nil {
		return nil, err
	}
	return rowsFromSnapshot(snapshot), nil
}

func rowsFromSnapshot(snapshot eebusruntime.SnapshotV1) []pairingRemote {
	index := map[string]int{}
	rows := []pairingRemote(nil)
	touch := func(ski string) (int, bool) {
		ski = normalizeSKI(ski)
		if ski == "" {
			return 0, false
		}
		if at, ok := index[ski]; ok {
			return at, true
		}
		rows = append(rows, pairingRemote{SKI: ski, ShipState: "unknown", PairingState: string(eebusraw.PairingStateUnknown)})
		index[ski] = len(rows) - 1
		return len(rows) - 1, true
	}
	for _, service := range snapshot.Services {
		at, ok := touch(service.SKI)
		if !ok {
			continue
		}
		if service.Paired {
			rows[at].PairingState = string(eebusraw.PairingStatePaired)
		} else if rows[at].PairingState == string(eebusraw.PairingStateUnknown) {
			rows[at].PairingState = string(eebusraw.PairingStateUnpaired)
		}
	}
	for _, session := range snapshot.Sessions {
		at, ok := touch(session.RemoteSKI)
		if !ok || session.State == "" {
			continue
		}
		rows[at].ShipState = string(session.State)
	}
	for _, pairing := range snapshot.Pairing {
		at, ok := touch(pairing.RemoteSKI)
		if !ok || pairing.State == "" {
			continue
		}
		rows[at].PairingState = string(pairing.State)
	}
	return rows
}

func (instance *peerInstance) adminSnapshot(ctx context.Context, view eebusruntime.AdminViewV1) (eebusruntime.AdminSnapshotV1, error) {
	instance.mu.Lock()
	admin := instance.admin
	instance.mu.Unlock()
	if admin == nil {
		return eebusruntime.AdminSnapshotV1{}, adminFailure(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable)
	}
	snapshot, failure := admin.Snapshot(ctx, eebusruntime.AdminSnapshotRequestV1{View: view})
	if failure != nil {
		return eebusruntime.AdminSnapshotV1{}, failure
	}
	instance.retainTerminalAction(snapshot.ActiveAction)
	return snapshot, nil
}

func (instance *peerInstance) rememberSelection(ski string, selection eebusruntime.SelectionHandleV1) {
	ski = normalizeSKI(ski)
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	if instance.pairing.selections == nil {
		instance.pairing.selections = map[string]eebusruntime.SelectionHandleV1{}
	}
	instance.pairing.selections[ski] = selection
}

func (instance *peerInstance) selectionFor(ski string) (eebusruntime.SelectionHandleV1, bool) {
	ski = normalizeSKI(ski)
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	selection, ok := instance.pairing.selections[ski]
	return selection, ok
}

func (instance *peerInstance) defaultElement(ski string) semdriver.Element {
	return semdriver.Element{
		Subject: semdriver.NodeRef{Bridge: "bridge.eebus", ID: semreg.ResourceID("resource." + string(instance.key) + "." + ski)},
		Key: semreg.FactKey{
			PackID: "pack.eebus-inbound", PackVersion: "1.0.0", FactID: "fact.remote-observation",
			Dimensions: []semreg.Dimension{},
		},
	}
}

func (instance *peerInstance) producer(ski string) semdriver.NodeRef {
	return semdriver.NodeRef{Bridge: "bridge.eebus", ID: semreg.ResourceID("resource." + string(instance.key) + ".producer." + ski)}
}

func (instance *peerInstance) defaultPath(ski string, generation uint64) string {
	return string(instance.key) + "/" + ski + "/" + strconv.FormatUint(generation, 10)
}

func trustedHandle(snapshot eebusruntime.AdminSnapshotV1, ski string) (eebusruntime.PartnerHandleV1, bool) {
	ski = normalizeSKI(ski)
	for _, partner := range snapshot.Trusted {
		if normalizeSKI(partner.SKI) == ski {
			return partner.Partner, true
		}
	}
	return eebusruntime.PartnerHandleV1{}, false
}

func discoveredObservation(snapshot eebusruntime.AdminSnapshotV1, ski string) (eebusruntime.ObservationHandleV1, bool) {
	ski = normalizeSKI(ski)
	for _, partner := range snapshot.Discovered {
		if normalizeSKI(partner.SKI) == ski {
			return partner.Observation, true
		}
	}
	return eebusruntime.ObservationHandleV1{}, false
}

func candidateHandle(snapshot eebusruntime.AdminSnapshotV1, ski string) (eebusruntime.CandidateHandleV1, bool) {
	ski = normalizeSKI(ski)
	for _, candidate := range snapshot.Candidates {
		if normalizeSKI(candidate.SKI) == ski {
			return candidate.Candidate, true
		}
	}
	return eebusruntime.CandidateHandleV1{}, false
}

func generationKey(ski string, generation uint64) string {
	return ski + "/" + strconv.FormatUint(generation, 10)
}

func pairingElementEqual(left, right semdriver.Element) bool {
	if left.Subject != right.Subject || left.Key.PackID != right.Key.PackID || left.Key.PackVersion != right.Key.PackVersion || left.Key.FactID != right.Key.FactID || len(left.Key.Dimensions) != len(right.Key.Dimensions) {
		return false
	}
	return reflect.DeepEqual(left.Key.Dimensions, right.Key.Dimensions)
}

func observedAt(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}
