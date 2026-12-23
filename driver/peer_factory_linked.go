package driver

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type peerLinks struct {
	links    []inbound.Link
	excluded []semreg.ResourceID
	done     chan struct{}
}

func configuredPeerLinks(config eebusruntime.Config) peerLinks {
	var configured peerLinks
	for _, link := range config.RemoteLinks {
		entity := make([]uint64, len(link.RemoteEntity))
		for index, part := range link.RemoteEntity {
			entity[index] = uint64(part)
		}
		configured.links = append(configured.links, inbound.Link{
			SKI: normalizeSKI(link.RemoteSKI), Entity: entity, Phase: link.Phase, Resource: link.Resource,
		})
	}
	for _, peer := range config.OutputVehiclePeers {
		configured.excluded = append(configured.excluded, peer.Vehicle)
	}
	return configured
}

func (monitoring *peerMonitoring) startLinks(session semdriver.Session) {
	monitoring.publisher.SetLinks(monitoring.links.links, monitoring.links.excluded, eebusfacade.CommitObservation)
	if _, ok := session.(semdriver.ObservationSession); !ok {
		return
	}
	done := make(chan struct{})
	monitoring.links.done = done
	go func() {
		ticker := time.NewTicker(startRetryDelay)
		defer ticker.Stop()
		for {
			monitoring.syncLinks()
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
}

func (monitoring *peerMonitoring) stopLinks() {
	if monitoring.links.done != nil {
		close(monitoring.links.done)
		monitoring.links.done = nil
	}
}

func (monitoring *peerMonitoring) syncLinks() {
	monitoring.mu.Lock()
	defer monitoring.mu.Unlock()
	if monitoring.session == nil {
		return
	}
	monitoring.publisher.SyncLinks(context.Background(), monitoring.session)
}

func (monitoring *peerMonitoring) linkStatus() []inbound.LinkStatus {
	if monitoring == nil {
		return nil
	}
	monitoring.mu.Lock()
	defer monitoring.mu.Unlock()
	if monitoring.publisher == nil {
		return nil
	}
	return monitoring.publisher.LinkStatus()
}

func (instance *peerInstance) linkStatus() []inbound.LinkStatus {
	instance.mu.Lock()
	monitoring := instance.monitoring
	instance.mu.Unlock()
	return monitoring.linkStatus()
}

func parseEEBusRemoteLinks(value string) ([]eebusruntime.RemoteLink, error) {
	var links []eebusruntime.RemoteLink
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		link, err := parseEEBusRemoteLink(item)
		if err != nil {
			return nil, fmt.Errorf("invalid eebus-remote-links entry %q: %w", item, err)
		}
		links = append(links, link)
	}
	return links, nil
}

func parseEEBusRemoteLink(item string) (eebusruntime.RemoteLink, error) {
	ski, rest, found := strings.Cut(item, "/")
	address, resource, separated := strings.Cut(rest, ":")
	if !found || !separated || ski == "" || address == "" || resource == "" {
		return eebusruntime.RemoteLink{}, errors.New("want ski/entity-address:resource")
	}
	address, phase, phased := strings.Cut(address, "/")
	if phased && phase == "" {
		return eebusruntime.RemoteLink{}, errors.New("the phase is empty")
	}
	link := eebusruntime.RemoteLink{Resource: semreg.ResourceID(resource), RemoteSKI: ski, Phase: phase}
	for _, part := range strings.Split(address, ".") {
		number, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return eebusruntime.RemoteLink{}, errors.New("the entity address is decimal numbers joined by dots")
		}
		link.RemoteEntity = append(link.RemoteEntity, uint(number))
	}
	return link, nil
}
