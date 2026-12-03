package eebusruntime

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestDHWOverrunOnlyNotifiesForNewContinuousSourceObservation(t *testing.T) {
	apply := func(entity *boundEntity, token string, observation *eebusfacade.DHWOverrunObservation) bool {
		return entity.observeDHWOverrun(LensResult{Family: "dhw", Facts: []LensFact{{
			Element: dhwOverrunElement, Value: LensValue{Kind: "symbol", Symbol: dhwOverrunElement + "." + token},
			Quality: LensQuality{Assertion: "observed", Freshness: "fresh"},
		}}}, observation)
	}
	previous := eebusfacade.DHWOverrunObservation{
		Binding: "a", Epoch: "epoch-1", Generation: "1", Candidate: "observed:a",
		Revision: "4", ClockEpoch: "clock-a", ReceiptNS: 100, Symbol: dhwOverrunElement + ".running",
	}
	next := previous
	next.Revision, next.ReceiptNS, next.Live, next.Symbol = "5", 102, true, dhwOverrunElement+".finished"

	var continuous boundEntity
	if apply(&continuous, "running", &previous) || !apply(&continuous, "finished", &next) ||
		apply(&continuous, "finished", &next) {
		t.Fatal("expected a single live completion event")
	}
	cases := map[string]func(*eebusfacade.DHWOverrunObservation){
		"resync":     func(x *eebusfacade.DHWOverrunObservation) { x.Live = false },
		"receipt":    func(x *eebusfacade.DHWOverrunObservation) { x.ReceiptNS = previous.ReceiptNS },
		"symbol":     func(x *eebusfacade.DHWOverrunObservation) { x.Symbol = previous.Symbol },
		"clock":      func(x *eebusfacade.DHWOverrunObservation) { x.ClockEpoch = "clock-b" },
		"binding":    func(x *eebusfacade.DHWOverrunObservation) { x.Binding = "b" },
		"generation": func(x *eebusfacade.DHWOverrunObservation) { x.Generation = "2" },
		"epoch":      func(x *eebusfacade.DHWOverrunObservation) { x.Epoch = "epoch-2" },
		"revision":   func(x *eebusfacade.DHWOverrunObservation) { x.Revision = previous.Revision },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			var entity boundEntity
			apply(&entity, "running", &previous)
			candidate := next
			mutate(&candidate)
			if apply(&entity, "finished", &candidate) {
				t.Fatal("unqualified completion reached the notification path")
			}
		})
	}
	var noBaseline boundEntity
	if apply(&noBaseline, "finished", &next) {
		t.Fatal("first observation was replayed as a notification")
	}
	var ambiguous boundEntity
	apply(&ambiguous, "running", &previous)
	fact := LensFact{Element: dhwOverrunElement, Value: LensValue{Kind: "symbol", Symbol: dhwOverrunElement + ".running"},
		Quality: LensQuality{Assertion: "observed", Freshness: "fresh"}}
	ambiguous.observeDHWOverrun(LensResult{Family: "dhw", Facts: []LensFact{fact, fact}}, &previous)
	if apply(&ambiguous, "finished", &next) {
		t.Fatal("ambiguous evidence preserved the predecessor's completion authority")
	}
	var withdrawn boundEntity
	apply(&withdrawn, "running", &previous)
	withdrawn.observeDHWOverrun(LensResult{Family: "dhw", MissingElements: []string{dhwOverrunElement}}, nil)
	if apply(&withdrawn, "finished", &next) {
		t.Fatal("loss preserved the predecessor's completion authority")
	}
}
