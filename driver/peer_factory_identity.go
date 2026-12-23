package driver

import (
	"errors"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const degradedResourceIdentityUnavailable degradedReason = "RESOURCE_IDENTITY_UNAVAILABLE"

type resourceIdentityFailure interface {
	error
	ResourceIdentityFailed()
}

func checkResourceScope(session semdriver.Session, instance semdriver.InstanceKey) error {
	identified, ok := session.(semdriver.ResourceIdentitySession)
	if !ok || identified.ResourceIdentity() == nil {
		return nil
	}
	scope := identified.ResourceIdentity().Scope()
	if scope.Driver != Kind || scope.Instance != instance {
		return errors.New("the eeBUS session is for another instance")
	}
	return nil
}

func (monitoring *peerMonitoring) recordIdentity(result inbound.Result, err error) error {
	var failure resourceIdentityFailure
	switch {
	case errors.As(err, &failure):
		monitoring.identityFailed.Store(true)
	case err == nil && len(result.Nodes) != 0:
		monitoring.identityFailed.Store(false)
	}
	return err
}

func (monitoring *peerMonitoring) identityUnavailable() bool {
	return monitoring != nil && monitoring.identityFailed.Load()
}
