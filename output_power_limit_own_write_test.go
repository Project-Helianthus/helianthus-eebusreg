package eebusruntime

import (
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// A failsafe limit that the output wrote by itself is released after the setting
// owner has been replaced or the entity withdrawn, also when the source has
// become a nominal maximum and no manager has ever written a limit.
func TestOutputBindingPowerLimitOwnWriteOutlivesTheSettingOwner(t *testing.T) {
	replacements := map[string]func(*testing.T, *DevicePowerLimitFixture, limitDirection, []OutputPowerLimitFallback){
		"same machine": func(*testing.T, *DevicePowerLimitFixture, limitDirection, []OutputPowerLimitFallback) {},
		"owner changed": func(_ *testing.T, fixture *DevicePowerLimitFixture, _ limitDirection, fallbacks []OutputPowerLimitFallback) {
			fixture.Binding.RetainSession(replacedOwnerFeed{deadlineOwnerFeed{fixture.feed}}, fallbacks)
		},
		"entity withdrawn": func(t *testing.T, fixture *DevicePowerLimitFixture, direction limitDirection, _ []OutputPowerLimitFallback) {
			if err := fixture.Binding.Withdraw(direction.resource); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, replace := range replacements {
		for _, direction := range limitDirections {
			t.Run(name+"/"+direction.name, func(t *testing.T) {
				fixture := NewDevicePowerLimitFixture(t, t.TempDir())
				fallbacks := []OutputPowerLimitFallback{{
					Resource: semreg.ResourceID(direction.resource), Direction: PowerLimitDirection(direction.name),
					Power: semreg.Quantity{Number: routerDecimal("7000"), Unit: "unit.watt"},
				}}
				fixture.Binding.RetainSession(deadlineOwnerFeed{fixture.feed}, fallbacks)
				before := direction.apply(t, fixture, "", "")
				direction.assertFailsafeSent(t, fixture, before, 7000)
				replace(t, fixture, direction, fallbacks)
				limit := direction.apply(t, fixture, direction.nominalFact, "9000")
				if replaced := limit.powerLimitMachine != before.powerLimitMachine; replaced != (name != "same machine") {
					t.Fatalf("machine replaced = %t", replaced)
				}
				if limit.managed {
					t.Fatal("no manager has written a limit")
				}
				fixture.assertNothingSent(t, direction.resource)
				reconcileTimerTest(limit, time.Now().Add(3*time.Hour))
				expiryReceive(t, fixture.port.callBound)
			})
		}
	}
}

// The unsent nominal maximum of a device says nothing about an equal failsafe
// limit that the device states afterwards.
func TestOutputBindingPowerLimitFailsafeEqualToAnUnsentNominalIsWritten(t *testing.T) {
	for _, direction := range limitDirections {
		t.Run(direction.name, func(t *testing.T) {
			fixture := NewDevicePowerLimitFixture(t, t.TempDir())
			direction.apply(t, fixture, direction.nominalFact, "9000")
			fixture.assertNothingSent(t, direction.resource)
			limit := direction.apply(t, fixture, direction.failsafeFact, "9000")
			if origin := limit.service.Failsafe().PowerOrigin; origin != operations.OriginDevice {
				t.Fatalf("origin %v", origin)
			}
			direction.assertFailsafeSent(t, fixture, limit, 9000)
		})
	}
}
