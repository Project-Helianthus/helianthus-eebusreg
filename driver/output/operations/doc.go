// Package operations is the controllable-system state machine for Limitation
// of Power Consumption and Limitation of Power Production.
//
// Each service is one use case on one resource. The two use cases do not share
// state. A service starts in init and obliges its failsafe power limit. Callers
// pass every instant; the package does not read the wall clock.
//
// A limit write in init, failsafe, or unlimited/autonomous is evaluated only
// after a heartbeat and within 60s of that heartbeat. The 120s timers are the
// init window, the heartbeat absence of limited and unlimited/controlled, and
// the failsafe heartbeat that is not followed by a limit write. Those timer
// rules are specified in the canonical helianthus-docs-eebus repository:
// https://github.com/Project-Helianthus/helianthus-docs-eebus
//
// A write outside the 60s window is not evaluated and does not apply a limit.
// The call still advances a timer that is already due, so a late limit write
// at the init deadline returns a negative acknowledgement and releases the
// failsafe obligation in that same call. The negative acknowledgement is the
// documented interpretation of this row and not a prescribed protocol reply.
//
// The route function is the setting-owner result. It runs only for a
// well-formed limit write inside the window, and it must not call the service.
// Accepted and protocol-ack results are acknowledged and reported accepted,
// not applied. Readback-confirmed is acknowledged and applied. Failed and
// refused results are negative acknowledgements and keep the previous limit.
// Unknown, including a missing route, is a negative acknowledgement and is
// not reported as success.
//
// A caller schedules the protocol's next transition and observes its current
// obligation. A local timer action can use the current setting owner's
// call-bound route, tied to the output's cancellation. The protocol timers
// never supply the execution deadline of a peer write. An inbound write uses
// the pending SPINE approval's original finite deadline.
//
// The package adds no confirmation step. Failsafe power and failsafe duration
// minimum values accepted from the energy guard are stored in the binding
// directory and loaded by the next service opened on that directory for the
// same resource and use case. Stored values do not start a service that has
// no device failsafe, nominal maximum, or declared fallback, and they are not
// applied to another resource or the other use case.
// A configuration write is confirmed after the new image and removal of
// the previous-image file have each been synced to the directory.
// Open uses a remaining previous-image file as the configuration and
// attempts to restore the main file from it.
// A failure of the final directory sync leaves the write unconfirmed, and
// the next Open loads whichever complete image is there.
package operations
