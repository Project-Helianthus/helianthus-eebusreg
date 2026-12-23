package eebusfacade_test

import (
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

// TestStatedIdentificationOfTheDeviceReachesTheNotice varies the field, the
// stating entity, a later statement and the connection. Reading another field,
// keeping a field the device no longer states, taking the data of another
// entity or keeping it across a reconnect fails one of the rows.
func TestStatedIdentificationOfTheDeviceReachesTheNotice(t *testing.T) {
	var last eebusfacade.RemoteSourceNotice
	peer := eebusfacade.NewMonitoredPeerForTest(t, strings.Repeat("c", 40), func(notice eebusfacade.RemoteSourceNotice) { last = notice })
	peer.Add(model.EntityTypeTypeDeviceInformation, 0)
	peer.Add(model.EntityTypeTypeEVSE, 1)
	text := func(value string) *model.DeviceClassificationStringType {
		if value == "" {
			return nil
		}
		return util.Ptr(model.DeviceClassificationStringType(value))
	}
	state := func(address uint, brand, vendor, serial string) {
		peer.Send([]uint{address}, model.CmdClassifierTypeReply, &model.DeviceClassificationManufacturerDataType{
			BrandName: text(brand), VendorName: text(vendor), SerialNumber: text(serial),
		})
	}
	requireStated := func(what, manufacturer, serial string) {
		t.Helper()
		if last.Manufacturer != manufacturer || last.Serial != serial {
			t.Fatalf("%s: stated %q %q, want %q %q", what, last.Manufacturer, last.Serial, manufacturer, serial)
		}
	}
	state(0, "Brand", "Vendor", "SERIAL-1")
	requireStated("both", "Brand", "SERIAL-1")
	state(1, "Part Brand", "Part Vendor", "PART-1")
	requireStated("another entity", "Brand", "SERIAL-1")
	state(0, "Brand", "Vendor", "")
	requireStated("no serial", "Brand", "")
	state(0, "", "Vendor", "SERIAL-2")
	requireStated("no brand", "", "SERIAL-2")
	state(0, "Brand", "Vendor", "SERIAL-1")
	peer.Reconnect(2)
	published := last.Generation
	peer.Announce(eebusfacade.MonitoredSupportForTest{
		Entity: []uint{1}, Actor: model.UseCaseActorTypeEVSE, UseCase: model.UseCaseNameTypeEVSECommissioningAndConfiguration, Scenarios: 1,
	})
	if last.Generation == published {
		t.Fatalf("no notice for the new connection: %+v", last)
	}
	requireStated("new connection", "", "")
}
