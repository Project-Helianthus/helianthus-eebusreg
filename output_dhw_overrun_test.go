package eebusruntime

import "testing"

func TestDHWOverrunOnlyNotifiesForNewContinuousSourceObservation(t *testing.T) {
	apply := func(entity *boundEntity, token string, observation *DHWOverrunObservation) bool {
		return entity.observeDHWOverrun(LensResult{Family: "dhw", Facts: []LensFact{{
			Element: dhwOverrunElement, Value: LensValue{Kind: "symbol", Symbol: dhwOverrunElement + "." + token},
			DHWOverrun: observation, Quality: LensQuality{Assertion: "observed", Freshness: "fresh"},
		}}})
	}
	previous := DHWOverrunObservation{
		Binding: "a", Epoch: "epoch-1", Generation: "1", Candidate: "observed:a",
		Revision: "4", ClockEpoch: "clock-a", ReceiptNS: 100,
	}
	next := previous
	next.Revision, next.ReceiptNS, next.Live = "5", 102, true

	var continuous boundEntity
	if apply(&continuous, "running", &previous) || !apply(&continuous, "finished", &next) ||
		apply(&continuous, "finished", &next) {
		t.Fatal("expected a single live completion event")
	}
	cases := map[string]func(*DHWOverrunObservation){
		"resync":     func(x *DHWOverrunObservation) { x.Live = false },
		"receipt":    func(x *DHWOverrunObservation) { x.ReceiptNS = previous.ReceiptNS },
		"clock":      func(x *DHWOverrunObservation) { x.ClockEpoch = "clock-b" },
		"binding":    func(x *DHWOverrunObservation) { x.Binding = "b" },
		"generation": func(x *DHWOverrunObservation) { x.Generation = "2" },
		"epoch":      func(x *DHWOverrunObservation) { x.Epoch = "epoch-2" },
		"revision":   func(x *DHWOverrunObservation) { x.Revision = previous.Revision },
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
		Quality: LensQuality{Assertion: "observed", Freshness: "fresh"}, DHWOverrun: &previous}
	ambiguous.observeDHWOverrun(LensResult{Family: "dhw", Facts: []LensFact{fact, fact}})
	if apply(&ambiguous, "finished", &next) {
		t.Fatal("ambiguous evidence preserved the predecessor's completion authority")
	}
	var withdrawn boundEntity
	apply(&withdrawn, "running", &previous)
	withdrawn.observeDHWOverrun(LensResult{Family: "dhw", MissingElements: []string{dhwOverrunElement}})
	if apply(&withdrawn, "finished", &next) {
		t.Fatal("loss preserved the predecessor's completion authority")
	}
}
