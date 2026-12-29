package driver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	portalContributionContract = "helianthus.gateway.portal-contribution/v1"
	portalSemanticKernel       = "helianthus.semantic.kernel/v1"
	portalManifestID           = "portal.eebus.evse"
	portalManifestVersion      = "1.0.0"
	portalNativeContractID     = "eebusreg.native"
	portalLens                 = "lens.energy_flow"
	// portalIDLimit is the contribution format's limit of an ID, in code points.
	portalIDLimit = 128
	// portalDerivedID starts the contributor ID of a key that is not used as it is.
	portalDerivedID = string(Kind) + ".sha256."
)

type portalManifest struct {
	Contract        string             `json:"contract"`
	ManifestID      string             `json:"manifest_id"`
	ManifestVersion string             `json:"manifest_version"`
	Contributor     portalContributor  `json:"contributor"`
	Requires        portalRequirements `json:"requires"`
	Groups          []portalGroup      `json:"groups"`
	Fields          []portalField      `json:"fields"`
	Views           []portalView       `json:"views"`
	Actions         []struct{}         `json:"actions"`
	Diagnostics     []struct{}         `json:"diagnostics"`
}

type portalContributor struct {
	DriverID       string               `json:"driver_id"`
	NativeContract portalNativeContract `json:"native_contract"`
}

type portalNativeContract struct {
	Owner    string `json:"owner"`
	Contract string `json:"contract"`
	Version  string `json:"version"`
}

type portalRequirements struct {
	SemanticKernel string           `json:"semantic_kernel"`
	Packs          []semreg.PackRef `json:"packs"`
}

type portalLabel struct {
	Key     string `json:"key"`
	Default string `json:"default"`
}

type portalGroup struct {
	ID              string      `json:"id"`
	Label           portalLabel `json:"label"`
	ResourceContext string      `json:"resource_context"`
	Order           int32       `json:"order"`
}

type portalField struct {
	ID            string               `json:"id"`
	Group         string               `json:"group"`
	Label         portalLabel          `json:"label"`
	Ref           semreg.DefinitionRef `json:"ref"`
	ServiceRef    semreg.DefinitionRef `json:"service_ref"`
	CapabilityRef semreg.DefinitionRef `json:"capability_ref"`
	UnitRef       semreg.DefinitionRef `json:"unit_ref"`
	Order         int32                `json:"order"`
}

type portalView struct {
	ID            string      `json:"id"`
	Group         string      `json:"group"`
	Label         portalLabel `json:"label"`
	Renderer      string      `json:"renderer"`
	Slot          string      `json:"slot"`
	Lens          string      `json:"lens"`
	FieldIDs      []string    `json:"field_ids"`
	DiagnosticIDs []string    `json:"diagnostic_ids"`
	Order         int32       `json:"order"`
}

type portalResource struct {
	group, kind, label string
	fields             []portalValue
}

type portalValue struct{ fact, label string }

var portalEVSEPack = semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}

func portalResources() []portalResource {
	return []portalResource{
		{"evse", "resource.evse", "Charging point", []portalValue{
			{"evse.ac.total_active_power", "Total active power"},
			{"evse.ac.frequency", "Frequency"},
		}},
		{"connector", "resource.connector", "Connector", []portalValue{
			{"evse.ac.connected_phases", "Connected phases"},
		}},
		{"phase", "resource.phase", "Phase", []portalValue{
			{"evse.ac.active_power", "Active power"},
			{"evse.ac.current", "Current"},
			{"evse.ac.voltage", "Voltage"},
		}},
		{"session", "resource.charging_session", "Charging session", []portalValue{
			{"evse.energy.session", "Session energy"},
		}},
		{"vehicle", "resource.vehicle", "Vehicle", []portalValue{
			{"evse.vehicle.state_of_charge", "State of charge"},
			{"evse.vehicle.state_of_health", "State of health"},
			{"evse.vehicle.battery_capacity", "Battery capacity"},
			{"evse.vehicle.travel_range", "Travel range"},
			{"evse.vehicle.minimum_power", "Minimum charging power"},
			{"evse.vehicle.maximum_power", "Maximum charging power"},
			{"evse.vehicle.standby_power", "Standby charging power"},
		}},
	}
}

// PortalContribution returns the Portal page of one planned instance as a
// helianthus.gateway.portal-contribution/v1 document. The page names the charger
// values the driver can publish, by resource kind. It holds no resource and no
// value: the host selects both. The call reads no instance or peer state. An
// instance this factory did not plan has no page and returns an error.
//
// The page names the instance key itself as its contributor. For a key the format
// cannot hold as an ID, because it is too long or is not valid UTF-8, and for a
// key that itself looks like such a digest, it names a digest of the key. The
// contributor is only the identity of the page: the instance keeps its key
// everywhere else. The IDs differ within this factory; a host that serves several
// drivers resolves a contributor that two of them state.
//
// A group's resource_context is a resource kind, not a resource identifier. States
// and texts are not on the page, because the format requires a unit on each field.
// The driver publishes the read service and read capability that a field names on
// each resource with an admitted charger observation, and withdraws both with the
// last of them. The page alone does not make a value appear in a host: the
// driver publishes no relation from a charging station to its charging points or
// from a charging point to its connector, because a peer does not state them. A
// charging station has no field, because the catalog declares no read capability
// for it.
func (f *Factory) PortalContribution(key semdriver.InstanceKey) ([]byte, error) {
	f.lock()
	_, planned := f.planned[key]
	f.unlock()
	if !planned {
		return nil, errors.New("instance was not planned by this factory")
	}
	catalog, err := graph.Embedded()
	if err != nil {
		return nil, err
	}
	units := map[semreg.DefinitionRef]semreg.DefinitionRef{}
	for _, field := range catalog.FieldMetadata() {
		if field.Unit.Ref != nil {
			units[field.Definition] = *field.Unit.Ref
		}
	}
	manifest := portalManifest{
		Contract: portalContributionContract, ManifestID: portalManifestID, ManifestVersion: portalManifestVersion,
		Contributor: portalContributor{
			DriverID:       portalContributorID(key),
			NativeContract: portalNativeContract{Owner: string(Kind), Contract: portalNativeContractID, Version: "1.0.0"},
		},
		Requires: portalRequirements{SemanticKernel: portalSemanticKernel, Packs: []semreg.PackRef{portalEVSEPack}},
		Actions:  []struct{}{}, Diagnostics: []struct{}{},
	}
	for order, resource := range portalResources() {
		label := portalLabel{Key: portalManifestID + "." + resource.group, Default: resource.label}
		manifest.Groups = append(manifest.Groups, portalGroup{
			ID: resource.group, Label: label, ResourceContext: resource.kind, Order: int32(order),
		})
		view := portalView{
			ID: resource.group, Group: resource.group, Label: label, Renderer: "field_table",
			Slot: "lens", Lens: portalLens, DiagnosticIDs: []string{}, Order: int32(order),
		}
		for _, value := range resource.fields {
			fact := portalDefinition(value.fact)
			unit, declared := units[fact]
			if !declared {
				return nil, errors.New("semantic catalog declares no unit for " + value.fact)
			}
			manifest.Fields = append(manifest.Fields, portalField{
				ID: value.fact, Group: resource.group,
				Label:         portalLabel{Key: portalManifestID + "." + value.fact, Default: value.label},
				Ref:           fact,
				ServiceRef:    portalDefinition("evse.service." + resource.group),
				CapabilityRef: portalDefinition("evse.capability.read." + resource.group),
				UnitRef:       unit, Order: int32(len(manifest.Fields)),
			})
			view.FieldIDs = append(view.FieldIDs, value.fact)
		}
		manifest.Views = append(manifest.Views, view)
	}
	return json.Marshal(manifest)
}

// portalContributorID returns the instance key, or a digest of its bytes when the
// contribution format cannot hold the key as an ID. A key that has the form of
// such a digest is digested too, so two keys never have the same ID.
func portalContributorID(key semdriver.InstanceKey) string {
	text := string(key)
	if utf8.ValidString(text) && utf8.RuneCountInString(text) <= portalIDLimit && !isPortalDerivedID(text) {
		return text
	}
	digest := sha256.Sum256([]byte(text))
	return portalDerivedID + hex.EncodeToString(digest[:])
}

func isPortalDerivedID(text string) bool {
	digits, found := strings.CutPrefix(text, portalDerivedID)
	return found && len(digits) == hex.EncodedLen(sha256.Size) && strings.Trim(digits, "0123456789abcdef") == ""
}

func portalDefinition(id string) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: portalEVSEPack, ID: semreg.DefinitionID(id), Version: portalEVSEPack.Version}
}
