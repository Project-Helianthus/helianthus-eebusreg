package driver

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
)

func (instance *peerInstance) startRuntime(ctx context.Context, monitored bool) (*peerMonitoring, error) {
	instance.mu.Lock()
	runtime, admin, readOnly := instance.runtime, instance.admin, instance.readOnly
	instance.mu.Unlock()
	monitoring, err := instance.startAttempt(ctx, runtime, monitored)
	if err == nil {
		if admin != nil {
			instance.mu.Lock()
			instance.degraded = ""
			instance.mu.Unlock()
		}
		return monitoring, nil
	}
	reason := classifyStartFailure(err)
	instance.mu.Lock()
	instance.degraded = reason
	instance.mu.Unlock()
	if admin == nil || readOnly == nil {
		return nil, err
	}
	if closeErr := runtime.Shutdown(); closeErr != nil {
		slog.Error("eeBUS operator runtime closure is unproven", "reason", string(reason))
		return nil, errors.Join(err, closeErr)
	}
	instance.mu.Lock()
	if ctx.Err() != nil || instance.fenced {
		instance.mu.Unlock()
		return nil, err
	}
	instance.runtime, instance.admin, instance.readOnly = readOnly, nil, nil
	instance.mu.Unlock()
	slog.Warn("eeBUS operator runtime did not start; starting the read-only runtime", "reason", string(reason))
	monitoring, fallbackErr := instance.startAttempt(ctx, readOnly, monitored)
	if fallbackErr != nil {
		fallbackErr = errors.Join(fallbackErr, readOnly.Shutdown())
		instance.mu.Lock()
		instance.degraded = classifyStartFailure(fallbackErr)
		instance.mu.Unlock()
		return nil, errors.Join(err, fallbackErr)
	}
	return monitoring, nil
}

func (instance *peerInstance) startAttempt(ctx context.Context, runtime eebusruntime.Runtime, monitored bool) (*peerMonitoring, error) {
	var monitoring *peerMonitoring
	if monitored {
		monitoring = new(peerMonitoring)
	}
	if err := runtime.Start(instance.transportContext(ctx, monitoring)); err != nil {
		monitoring.close()
		return nil, err
	}
	return monitoring, nil
}

func classifyStartFailure(err error) degradedReason {
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"protected credentials", "local identity", "certificate", "private key", " ski", "ski "} {
		if strings.Contains(message, marker) {
			return degradedLocalIdentityUnavailable
		}
	}
	for _, marker := range []string{"listener", "listen ", "bind ", "address already in use"} {
		if strings.Contains(message, marker) {
			return degradedListenerUnavailable
		}
	}
	return degradedRuntimeFactoryUnavailable
}
