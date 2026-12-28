package driver

import (
	"fmt"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func appendMonitored(remote *inbound.Remote, notice eebusfacade.RemoteSourceNotice) {
	device := notice.Monitored
	if device.Generation != remote.Generation || device.Device == "" ||
		(remote.Device != "" && remote.Device != device.Device) {
		return
	}
	remote.MultipleChargers = device.MultipleChargers
	for _, source := range device.Entities {
		if len(source.Entity) == 0 {
			continue
		}
		remote.Device = device.Device
		index := slices.IndexFunc(remote.Entities, func(entity inbound.Entity) bool {
			return slices.Equal(entity.Address, source.Entity)
		})
		if index == -1 {
			index = len(remote.Entities)
			remote.Entities = append(remote.Entities, inbound.Entity{Type: source.EntityType, Address: source.Entity})
		}
		entity := &remote.Entities[index]
		if entity.Type != source.EntityType || (entity.Actor != "" && entity.Actor != source.Actor) {
			continue
		}
		entity.Actor, entity.Parent = source.Actor, source.Parent
		for _, value := range source.Readings {
			if value.ObservedAt.IsZero() {
				continue
			}
			entity.Readings = append(entity.Readings, inbound.Reading{
				Field: value.Field, Phase: value.Phase, Text: value.Text, Unit: value.Unit, Carrier: value.Carrier,
				Rank: value.Rank, Generation: device.Generation, ObservedUnix: value.ObservedAt.UnixNano(),
				Feature:         fmt.Sprintf("ski/%s/%s", remote.SKI, value.Selector),
				EnergyDirection: value.EnergyDirection, WithdrawOnStop: true, WithdrawOnAbsence: true,
			})
		}
	}
}
