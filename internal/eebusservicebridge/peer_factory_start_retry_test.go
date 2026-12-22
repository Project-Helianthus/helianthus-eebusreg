package eebusservicebridge_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
)

type failedStartCounter struct {
	slog.Handler
	failed *atomic.Int64
	onNth  func(int64)
}

func (counter failedStartCounter) Handle(ctx context.Context, record slog.Record) error {
	if strings.HasPrefix(record.Message, "eeBUS operator runtime did not start") {
		counter.onNth(counter.failed.Add(1))
	}
	return counter.Handler.Handle(ctx, record)
}

func TestRegisteredPeerStartIsAttemptedThreeTimes(t *testing.T) {
	for _, test := range []struct {
		name         string
		releaseAfter int64
		want         life.ObservedState
		failures     int64
	}{
		{name: "two failures then success", releaseAfter: 2, want: life.ObservedRunning, failures: 2},
		{name: "three failures", want: life.ObservedFailed, failures: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			network := replayNetworkForTest(t)
			occupied, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(replayEndpoint(network.address, 0)))
			requireReplay(t, err)
			t.Cleanup(func() { _ = occupied.Close() })
			instance := replayInstance(t, filepath.Join(replayRoot(t), "node"), network, string(eebusdriver.PrimaryInstance),
				&replayPeer{ski: strings.Repeat("a", 40)})
			var options eebusruntime.Config
			requireReplay(t, json.Unmarshal(instance.Options, &options))
			options.ListenAddress = replayEndpoint(network.address, uint16(occupied.Addr().(*net.TCPAddr).Port))
			instance.Options, err = json.Marshal(options)
			requireReplay(t, err)

			var failed atomic.Int64
			previous := slog.Default()
			slog.SetDefault(slog.New(failedStartCounter{Handler: slog.NewTextHandler(io.Discard, nil), failed: &failed, onNth: func(n int64) {
				if n == test.releaseAfter {
					time.AfterFunc(time.Second, func() { _ = occupied.Close() })
				}
			}}))
			t.Cleanup(func() { slog.SetDefault(previous) })

			started := time.Now()
			site, err := host.Open(ctx, host.Config{
				InstallationKey: replayInstallation, BridgeID: replayBridge, StateDir: t.TempDir(),
				Instances: []host.InstanceConfig{instance},
			}, eebusdriver.NewFactory())
			requireReplay(t, err)
			t.Cleanup(func() {
				closeCtx, cancelClose := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancelClose()
				requireReplay(t, site.Close(closeCtx))
			})
			requireReplay(t, site.Start(ctx))
			ref := life.Ref{Driver: eebusdriver.Kind, Instance: instance.Instance}
			waitReplay(t, ctx, "the final state of the instance start", func() bool {
				status, err := site.Snapshot(ref)
				requireReplay(t, err)
				if status.ObservedState != life.ObservedStarting && status.ObservedState != test.want {
					if status.ObservedState == life.ObservedRunning || status.ObservedState == life.ObservedFailed {
						t.Fatalf("instance is %s (%s), want %s", status.ObservedState, status.Reason, test.want)
					}
				}
				return status.ObservedState == test.want
			})
			if elapsed := time.Since(started); elapsed < 10*time.Second || failed.Load() != test.failures {
				t.Fatalf("%d failed attempts in %s, want %d with five seconds between attempts", failed.Load(), elapsed, test.failures)
			}
			if test.want == life.ObservedFailed {
				time.Sleep(7 * time.Second)
				if failed.Load() != test.failures {
					t.Fatalf("a fourth attempt ran after %d failures", test.failures)
				}
			}
		})
	}
}
