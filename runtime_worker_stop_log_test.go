package eebusruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
)

type runtimeLogBackend struct {
	run func(func(SnapshotV1)) error
}

func (b runtimeLogBackend) Run(_ context.Context, publish func(SnapshotV1)) error {
	return b.run(publish)
}

func (b runtimeLogBackend) Close() error { return nil }

type nativeRuntimeLogBackend struct {
	run func(func(NativeSnapshotV2)) error
}

func (b nativeRuntimeLogBackend) Run(_ context.Context, publish func(NativeSnapshotV2)) error {
	return b.run(publish)
}

func (b nativeRuntimeLogBackend) Close() error { return nil }

func TestRuntimeWorkerStopLog(t *testing.T) {
	const remoteIdentity = "synthetic-remote-identity"
	backendErr := errors.New(remoteIdentity)
	for _, version := range []string{"v1", "v2"} {
		for _, cause := range []string{"backend_run_error", "backend_run_ended", "snapshot_refused"} {
			t.Run(version+"/"+cause, func(t *testing.T) {
				var output bytes.Buffer
				old := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
				defer slog.SetDefault(old)

				run := func(reject func()) error {
					switch cause {
					case "backend_run_error":
						return backendErr
					case "snapshot_refused":
						reject()
						reject()
						return backendErr
					default:
						return nil
					}
				}
				ctx := context.Background()
				done := make(chan struct{})
				if version == "v1" {
					runtime := &runtimeImplementation{}
					backend := runtimeLogBackend{run: func(publish func(SnapshotV1)) error {
						return run(func() {
							publish(SnapshotV1{Pairing: []PairingObservationV1{{RemoteSKI: remoteIdentity}}})
						})
					}}
					runtime.runBackend(ctx, backend, done, runtime.publishSnapshot)
				} else {
					runtime := &nativeRuntimeV2Implementation{}
					backend := nativeRuntimeLogBackend{run: func(publish func(NativeSnapshotV2)) error {
						return run(func() {
							publish(NativeSnapshotV2{Pairing: []NativePairingObservationV2{{RemoteSKI: remoteIdentity}}})
						})
					}}
					runtime.runBackend(ctx, backend, done)
				}
				if got := output.String(); strings.Count(got, "\n") != 1 || strings.Contains(got, remoteIdentity) {
					t.Fatalf("expected one worker log line without a remote identity, got %q", got)
				}
				var record struct {
					Message    string `json:"msg"`
					Cause      string `json:"cause"`
					Runtime    string `json:"runtime"`
					Validation string `json:"validation"`
				}
				if err := json.Unmarshal(output.Bytes(), &record); err != nil {
					t.Fatalf("decode worker log: %v", err)
				}
				if record.Message != "eeBUS runtime worker stopped" || record.Cause != cause || record.Runtime != version {
					t.Fatalf("unexpected worker log: %s", output.String())
				}
				wantValidation := ""
				if cause == "snapshot_refused" {
					contract := SnapshotContractV1
					if version == "v2" {
						contract = NativeSnapshotContractV2
					}
					wantValidation = "contract must be " + strconv.Quote(contract)
				}
				if record.Validation != wantValidation {
					t.Fatalf("validation identifier = %q, want %q", record.Validation, wantValidation)
				}
			})
		}
	}
}
