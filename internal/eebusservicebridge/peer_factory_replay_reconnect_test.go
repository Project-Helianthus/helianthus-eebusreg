package eebusservicebridge_test

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestReplayReconnectWaitsForItsPartnerToBeFound(t *testing.T) {
	for _, test := range []struct {
		name    string
		answers []string
		arrives int // the retry during which the partner opens its link; 0 is before the first retry
	}{
		{name: "link before the first retry", answers: []string{"discovery_unavailable", "candidate_busy"}},
		{name: "link during a retry", answers: []string{"discovery_unavailable", "candidate_busy"}, arrives: 1},
		{name: "link kept over several retries", answers: []string{"discovery_unavailable", "discovery_unavailable", "candidate_busy"}, arrives: 1},
		{name: "stale observation does not show the partner", answers: []string{"discovery_unavailable", "observation_stale", "candidate_busy"}},
		{name: "state conflict does not show the partner", answers: []string{"discovery_unavailable", "state_conflict", "candidate_busy"}},
		{name: "retry accepted after the partner is found", answers: []string{"discovery_unavailable", "ok"}, arrives: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			peer := &replayPeer{connections: make(chan replayConnection, 1)}
			want := replayConnection{ski: "fixture-peer", done: make(chan struct{})}
			if test.arrives == 0 {
				peer.connections <- want
			}
			attempts := 0
			connection := awaitReplayReconnect(t, ctx, peer, time.Millisecond, func() error {
				if attempts == len(test.answers) {
					t.Fatal("retried after the partner was found")
				}
				attempts++
				if attempts == test.arrives {
					peer.connections <- want
				}
				if answer := test.answers[attempts-1]; answer != "ok" {
					return errors.New(answer)
				}
				return nil
			}, func() time.Time {
				t.Fatal("retry unexpectedly read backoff")
				return time.Time{}
			})
			if attempts != len(test.answers) || connection.done != want.done {
				t.Fatalf("reconnect finished after %d retries, want %d and the link of the partner", attempts, len(test.answers))
			}
		})
	}
}
