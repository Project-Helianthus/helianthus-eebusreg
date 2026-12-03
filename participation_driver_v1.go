package eebusruntime

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// ParticipationDriverV1 is the hook through which a gateway reads and changes eeBUS
// participation. This module defines the contract only; no constructor here returns an
// implementation. Callers bound every call with a context deadline of at most 30 seconds, and an
// implementation returns fixed failure categories rather than native payloads and keeps the last
// applied state and its native identity after a failed or partial apply.
type ParticipationDriverV1 interface {
	// Participation returns the current contribution; callers validate it before display.
	Participation(context.Context) (ParticipationContributionV1, error)
	// ApplyParticipation applies a complete configuration under the request's preconditions. A
	// retry reuses the idempotency key with an identical payload and never starts a competing
	// apply.
	ApplyParticipation(context.Context, ParticipationApplyRequestV1) (ParticipationApplyResultV1, error)
	// OperatorAdmin returns the AdminV1 surface for discovery, trust and connection actions;
	// participation keeps no trust store of its own.
	OperatorAdmin() AdminV1
}

// ParticipationApplyRequestV1 asks a driver to apply Configuration. The embedded precondition
// carries the expected native state revision and the idempotency key. The request is an
// in-process value without a public JSON shape: the embedded precondition's MarshalJSON refuses
// to encode it.
type ParticipationApplyRequestV1 struct {
	MutationPreconditionV1
	Configuration ParticipationConfigurationV1
}

var participationIDV1 = regexp.MustCompile(`^[0-9a-f]{32}$`)
var participationInterfaceV1 = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
var participationVersionV1 = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var participationPathV1 = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)

// Validate checks the shape rules documented on ParticipationConfigurationV1,
// ParticipationListenerV1 and ParticipationBindingV1, including element membership in the
// pinned common catalog. Resource and peer references are checked for shape. Their live
// resolution and interface availability belong to the implementation.
func (configuration ParticipationConfigurationV1) Validate() error {
	if configuration.Contract != ParticipationContractV1 || configuration.Revision == 0 {
		return errors.New("participation contract or revision is invalid")
	}
	if !participationIDV1.MatchString(configuration.LocalParticipant) {
		return errors.New("local participant reference is invalid")
	}
	listener := configuration.Listener
	if configuration.Enabled || listener != (ParticipationListenerV1{}) {
		if listener.Interface != strings.TrimSpace(listener.Interface) || !participationInterfaceV1.MatchString(listener.Interface) || runtimeWildcard(listener.Interface) {
			return errors.New("participation listener interface is invalid")
		}
		if err := validateRuntimeListenAddress(listener.Address); err != nil {
			return errors.New("participation listener address is invalid")
		}
	}
	if len(configuration.Bindings) > 256 {
		return errors.New("participation binding limit exceeded")
	}
	seen := make(map[string]bool, len(configuration.Bindings))
	for _, binding := range configuration.Bindings {
		for _, id := range []string{binding.ID, binding.PeerParticipant, binding.LocalCapability, binding.PeerCapability} {
			if !participationIDV1.MatchString(id) {
				return errors.New("participation binding reference is invalid")
			}
		}
		if err := validateParticipationSelection(binding.Selection); err != nil {
			return err
		}
		if seen[binding.ID] || binding.PeerParticipant == configuration.LocalParticipant {
			return errors.New("participation binding identity is invalid")
		}
		seen[binding.ID] = true
		if binding.Direction != ParticipationDirectionV1Send && binding.Direction != ParticipationDirectionV1Receive {
			return errors.New("participation binding direction is invalid")
		}
		if len(binding.Permissions) == 0 || !participationPermissionsValidV1(binding.Permissions) {
			return errors.New("participation binding permissions are invalid")
		}
	}
	return nil
}

func validateParticipationSelection(selection ParticipationSelection) error {
	if selection.ResourceID.Validate() != nil {
		return errors.New("participation selection resource reference is invalid")
	}
	catalog, err := graph.Embedded()
	if err != nil {
		return errors.New("participation element catalog is unavailable")
	}
	element := graph.CoreElement(selection.ElementID, semreg.SemanticVersion(selection.ElementVersion))
	if selection.PackID != "" || selection.PackVersion != "" {
		element = graph.PackElement(semreg.DefinitionRef{
			ID: selection.ElementID, Version: semreg.SemanticVersion(selection.ElementVersion),
			Pack: semreg.PackRef{ID: selection.PackID, Version: semreg.SemanticVersion(selection.PackVersion)},
		})
	}
	disposition, found := catalog.DispositionOf(element)
	if !found || disposition != graph.DispositionMember {
		return errors.New("participation selection has no common element")
	}
	return nil
}

// ValidateParticipationChangeV1 admits next as the successor of previous: both must be valid,
// next.Revision must be previous.Revision plus one without overflow, the local participant must
// not change (an identity reset is a separate operation), and a binding ID kept in both must keep
// its target. Bindings may be added or removed and their permissions changed.
func ValidateParticipationChangeV1(previous, next ParticipationConfigurationV1) error {
	if err := previous.Validate(); err != nil {
		return err
	}
	if err := next.Validate(); err != nil {
		return err
	}
	if previous.Revision == ^uint64(0) || next.Revision != previous.Revision+1 {
		return errors.New("participation configuration revision conflict")
	}
	if next.LocalParticipant != previous.LocalParticipant {
		return errors.New("participation local identity replacement requires separate reset")
	}
	old := make(map[string]ParticipationBindingV1, len(previous.Bindings))
	for _, binding := range previous.Bindings {
		old[binding.ID] = binding
	}
	for _, binding := range next.Bindings {
		prior, exists := old[binding.ID]
		if !exists {
			continue
		}
		if !participationBindingSameTargetV1(prior, binding) {
			return errors.New("participation binding replacement requires a new identity")
		}
	}
	return nil
}

// Validate checks both configurations, the saved and applied revision rules, that every binding
// in their union is observed exactly once at the right revision, that grants stay within the
// configured permissions, and the state requirements documented on ParticipationStateV1. It
// reports the first violation with a fixed message.
func (contribution ParticipationContributionV1) Validate() error {
	configuration := contribution.Configuration
	if err := configuration.Validate(); err != nil {
		return err
	}
	if contribution.ObservedAt.IsZero() || contribution.AppliedRevision > configuration.Revision {
		return errors.New("participation observation revision or timestamp is invalid")
	}
	if !participationStateValidV1(contribution.ListenerState) || contribution.ListenerState == ParticipationStateV1Incompatible {
		return errors.New("participation listener state is invalid")
	}
	applied := contribution.AppliedConfiguration
	configured := make(map[string]ParticipationBindingV1, len(configuration.Bindings))
	for _, binding := range configuration.Bindings {
		configured[binding.ID] = binding
	}
	operating := make(map[string]ParticipationBindingV1)
	expected := make(map[string]bool, len(configuration.Bindings))
	for id := range configured {
		expected[id] = true
	}
	if applied == nil {
		if contribution.AppliedRevision != 0 {
			return errors.New("participation applied configuration is missing")
		}
	} else {
		if err := applied.Validate(); err != nil {
			return err
		}
		if applied.Revision != contribution.AppliedRevision || applied.LocalParticipant != configuration.LocalParticipant {
			return errors.New("participation applied revision or local identity is invalid")
		}
		if applied.Revision == configuration.Revision && !participationConfigurationsEqualV1(*applied, configuration) {
			return errors.New("participation same revision has different configurations")
		}
		for _, binding := range applied.Bindings {
			if saved, exists := configured[binding.ID]; exists && !participationBindingSameTargetV1(saved, binding) {
				return errors.New("participation saved and applied binding identities differ")
			}
			operating[binding.ID] = binding
			expected[binding.ID] = true
		}
	}
	if contribution.ListenerState == ParticipationStateV1Active && (applied == nil || !applied.Enabled) {
		return errors.New("participation listener lacks an enabled applied configuration")
	}
	if len(contribution.Bindings) != len(expected) {
		return errors.New("participation observations must preserve every saved and applied binding")
	}
	seen := make(map[string]bool, len(contribution.Bindings))
	for _, observation := range contribution.Bindings {
		binding, isApplied := operating[observation.ID]
		revision := contribution.AppliedRevision
		if !isApplied {
			binding = configured[observation.ID]
			revision = configuration.Revision
		}
		if !expected[observation.ID] || seen[observation.ID] || observation.ConfigurationRevision != revision {
			return errors.New("participation observation identity or revision is invalid")
		}
		seen[observation.ID] = true
		if !participationStateValidV1(observation.State) || !participationPermissionsValidV1(observation.Granted) {
			return errors.New("participation observation state or grant is invalid")
		}
		if !isApplied && (len(observation.Granted) > 0 || observation.Negotiated || observation.State == ParticipationStateV1Active) {
			return errors.New("participation unapplied binding cannot have operating authority")
		}
		for _, grant := range observation.Granted {
			if !slices.Contains(binding.Permissions, grant) {
				return errors.New("participation grant exceeds observation configuration permission")
			}
		}
		switch observation.Compatibility {
		case ParticipationCompatibilityV1Unknown, ParticipationCompatibilityV1Compatible, ParticipationCompatibilityV1Incompatible:
		default:
			return errors.New("participation compatibility is invalid")
		}
		switch observation.Admission {
		case ParticipationAdmissionV1Unknown, ParticipationAdmissionV1Candidate, ParticipationAdmissionV1Qualified, ParticipationAdmissionV1Promoted, ParticipationAdmissionV1Unsupported:
		default:
			return errors.New("participation admission is invalid")
		}
		switch observation.ControlOutcome {
		case ParticipationControlOutcomeV1NotRequested, ParticipationControlOutcomeV1Rejected, ParticipationControlOutcomeV1Accepted, ParticipationControlOutcomeV1Unknown:
		default:
			return errors.New("participation control outcome is invalid")
		}
		if !participationFailureValidV1(observation.Failure) {
			return errors.New("participation failure is invalid")
		}
		failed := observation.Failure != ParticipationFailureV1None
		if failed != (observation.State == ParticipationStateV1Error) {
			return errors.New("participation failure must have an error state")
		}
		if (observation.ControlOutcome == ParticipationControlOutcomeV1Rejected || observation.ControlOutcome == ParticipationControlOutcomeV1Unknown) && !failed {
			return errors.New("participation rejected or uncertain control requires an error state")
		}
		if observation.State == ParticipationStateV1Offline && observation.PeerOnline {
			return errors.New("participation offline state contradicts peer observation")
		}
		if observation.State == ParticipationStateV1Incompatible && observation.Compatibility != ParticipationCompatibilityV1Incompatible {
			return errors.New("participation incompatible state contradicts capability observation")
		}
		nativePresent := observation.Provenance.Native != nil
		if nativePresent {
			if len(observation.Provenance.Native.Objects) > 256 {
				return errors.New("participation native evidence object limit exceeded")
			}
			if err := observation.Provenance.Native.Validate(); err != nil {
				return errors.New("participation native provenance is invalid")
			}
		}
		for _, version := range []*string{observation.Provenance.TransportVersion, observation.Provenance.DataModelVersion} {
			if version != nil && !participationVersionV1.MatchString(*version) {
				return errors.New("participation native version is invalid")
			}
		}
		if err := validateParticipationLosses(observation.Losses); err != nil {
			return err
		}
		if observation.State == ParticipationStateV1Active {
			if len(observation.Granted) == 0 || !isApplied || !applied.Enabled || contribution.ListenerState != ParticipationStateV1Active || !observation.PeerOnline || !observation.Trusted || observation.Compatibility != ParticipationCompatibilityV1Compatible || (observation.Admission != ParticipationAdmissionV1Promoted && observation.Admission != ParticipationAdmissionV1Qualified) || !observation.Negotiated {
				return errors.New("participation active state lacks established operation")
			}
			if !nativePresent || observation.Provenance.Native.DataHash == "" || observation.Provenance.TransportVersion == nil || observation.Provenance.DataModelVersion == nil {
				return errors.New("participation active state lacks native provenance")
			}
		}
	}
	return nil
}

// ValidateParticipationControlV1 reports whether bindingID is eligible for control: the
// contribution is valid, the saved configuration is enabled and grants control on that binding,
// and its observation is active with a control grant. Projection loss, including a loss with
// ControlSafe false, does not condition eligibility. It is a pure eligibility check, not
// authorization or dispatch; a saved removal, revocation or disable therefore rejects control
// even while the older binding is still observed as active.
func ValidateParticipationControlV1(contribution ParticipationContributionV1, bindingID string) error {
	if err := contribution.Validate(); err != nil {
		return err
	}
	if !contribution.Configuration.Enabled {
		return errors.New("participation control is unavailable")
	}
	allowed := false
	for _, binding := range contribution.Configuration.Bindings {
		if binding.ID == bindingID && slices.Contains(binding.Permissions, ParticipationPermissionV1Control) {
			allowed = true
			break
		}
	}
	if !allowed {
		return errors.New("participation control is unavailable")
	}
	for _, observation := range contribution.Bindings {
		if observation.ID == bindingID && observation.State == ParticipationStateV1Active && slices.Contains(observation.Granted, ParticipationPermissionV1Control) {
			return nil
		}
	}
	return errors.New("participation control is unavailable")
}

func participationStateValidV1(state ParticipationStateV1) bool {
	switch state {
	case ParticipationStateV1Configured, ParticipationStateV1Offline, ParticipationStateV1Incompatible, ParticipationStateV1Active, ParticipationStateV1Error:
		return true
	default:
		return false
	}
}

func participationPermissionsValidV1(permissions []ParticipationPermissionV1) bool {
	if len(permissions) > 2 {
		return false
	}
	seen := map[ParticipationPermissionV1]bool{}
	for _, permission := range permissions {
		if (permission != ParticipationPermissionV1Observe && permission != ParticipationPermissionV1Control) || seen[permission] {
			return false
		}
		seen[permission] = true
	}
	return true
}

// Validate checks the rules documented on ParticipationApplyResultV1. A result that fails it must
// not be displayed; the caller inspects the contribution again instead.
func (result ParticipationApplyResultV1) Validate() error {
	if result.StateRevision == 0 || !participationStateValidV1(result.State) || !participationFailureValidV1(result.Failure) {
		return errors.New("participation apply result is invalid")
	}
	if (result.Failure != ParticipationFailureV1None) != (result.State == ParticipationStateV1Error) {
		return errors.New("participation apply failure must have an error state")
	}
	if result.State == ParticipationStateV1Active && result.AppliedRevision == 0 {
		return errors.New("participation active apply result requires an applied revision")
	}
	return nil
}

func validateParticipationLosses(losses []ParticipationLossV1) error {
	if len(losses) > 256 {
		return errors.New("participation loss limit exceeded")
	}
	for _, loss := range losses {
		if loss.TargetID.Validate() != nil || loss.TargetVersion.Validate() != nil {
			return errors.New("participation loss target reference is invalid")
		}
		if len(loss.NativePath) > 256 || !participationPathV1.MatchString(loss.NativePath) {
			return errors.New("participation native loss path is invalid")
		}
		switch loss.Code {
		case ParticipationLossCodeV1Omitted, ParticipationLossCodeV1Transformed, ParticipationLossCodeV1Unknown:
		default:
			return errors.New("participation loss code is invalid")
		}
	}
	return nil
}

func participationBindingSameTargetV1(left, right ParticipationBindingV1) bool {
	return left.ID == right.ID && left.PeerParticipant == right.PeerParticipant && left.LocalCapability == right.LocalCapability && left.PeerCapability == right.PeerCapability && left.Selection == right.Selection && left.Direction == right.Direction
}

func participationFailureValidV1(failure ParticipationFailureV1) bool {
	switch failure {
	case ParticipationFailureV1None, ParticipationFailureV1Authorization, ParticipationFailureV1Negotiation, ParticipationFailureV1Listener, ParticipationFailureV1Persistence, ParticipationFailureV1Recovery:
		return true
	default:
		return false
	}
}

func participationConfigurationsEqualV1(left, right ParticipationConfigurationV1) bool {
	if left.Contract != right.Contract || left.Revision != right.Revision || left.LocalParticipant != right.LocalParticipant || left.Enabled != right.Enabled || left.Listener != right.Listener || left.DiscoveryEnabled != right.DiscoveryEnabled || len(left.Bindings) != len(right.Bindings) {
		return false
	}
	bindings := make(map[string]ParticipationBindingV1, len(right.Bindings))
	for _, binding := range right.Bindings {
		bindings[binding.ID] = binding
	}
	for _, binding := range left.Bindings {
		other, exists := bindings[binding.ID]
		if !exists || !participationBindingSameTargetV1(binding, other) || len(binding.Permissions) != len(other.Permissions) {
			return false
		}
		for _, permission := range binding.Permissions {
			if !slices.Contains(other.Permissions, permission) {
				return false
			}
		}
	}
	return true
}
