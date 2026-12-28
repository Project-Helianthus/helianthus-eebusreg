# Helianthus eeBUS Registry

`helianthus-eebusreg` is the public eeBUS-native registry and runtime boundary
for Project Helianthus. It owns protocol-native identity and qualification,
bounded native snapshots, evidence references, and the public runtime contracts
that expose those records without turning them into cross-protocol semantics.

EEBUS software is public Helianthus 0.7 scope. This repository does not depend
on private Helianthus hardware, and its public build and tests require no device,
credential, pairing material, private capture, or sibling checkout.

## Ownership Boundaries

The public package boundaries are:

- `eebusruntime` at the module root: runtime lifecycle, native snapshots,
  pairing observations, and the bounded operator-facing contract;
- [`eebusraw`](./eebusraw): eeBUS-native identity, feature, value, failure, and
  mutation data contracts;
- [`eebusevidence`](./eebusevidence): evidence references and deterministic
  evidence envelopes; and
- public `driver/` packages (a directory `driver` or below, named by its last
  path segment): eeBUS drivers that implement the SemReg driver contract. A
  `driver/` package may import `semreg/v1`, `semreg/v1/driver`,
  `semreg/v1/roweval`, `semreg/v1/catalog`, `semreg/v1/operation` and
  `semreg/v1/graph` (exact leaves, no broader `semreg/v1` prefix), its pinned
  SHIP/SPINE stack, and `internal/eebusfacade` while no internal type appears in
  an exported declaration. It imports no SemReg host or runtime package and no
  gateway or consumer module. A driver instance comes only from its constructor,
  so several instances run side by side with no process-global instance. Trust
  changes only through SHIP pairing.

The surrounding repositories keep separate responsibilities:

| Layer | Owner and boundary |
| --- | --- |
| SHIP transport | [`helianthus-ship-go`](https://github.com/Project-Helianthus/helianthus-ship-go) owns its SHIP implementation. It is a temporary upstream fork/dependency, not a Helianthus product or semantic owner. |
| SPINE data model | [`helianthus-spine-go`](https://github.com/Project-Helianthus/helianthus-spine-go) owns its SPINE implementation. It is also a temporary upstream fork/dependency. |
| eeBUS integration | [`helianthus-eebus-go`](https://github.com/Project-Helianthus/helianthus-eebus-go) supplies the integration/runtime dependency over SHIP and SPINE. Its declared implementation versions do not establish the current normative eeBUS corpus. |
| Native registry and runtime contract | This repository owns native identity, qualification, evidence, snapshots, and its public runtime API. SHIP/SPINE and vendor implementation types remain behind internal boundaries. |
| Gateway composition | [`helianthus-gateway`](https://github.com/Project-Helianthus/helianthus-gateway) composes enabled runtime providers and public read surfaces. It does not own eeBUS identity or canonical semantic types. |
| Protocol-neutral semantics | [`helianthus-semreg`](https://github.com/Project-Helianthus/helianthus-semreg) owns canonical domain types, evaluation, selection, provenance, freshness, quality, and explicit projection loss. Promotion is selective: only a promoted result reaches consumers, and native evidence remains available here. |
| Consumers | Portal, MCP, GraphQL, and Home Assistant present the stable contract slices they implement. Planned public EEBUS and Matter output bindings will consume promoted contracts; public scope does not imply completed integration. Consumers do not decode SPINE, qualify native evidence, or select their own competing semantic facts. |

Durable eeBUS protocol facts, device notes, architecture, public evidence, and
reverse-engineering records belong in
[`helianthus-docs-eebus`](https://github.com/Project-Helianthus/helianthus-docs-eebus).
This README is a repository summary and contributor route, not a copy of that
canonical documentation.

## Current Public Maturity

The maturity summary below describes an inspected development snapshot; branch
links can move and do not establish current release or qualification status.

| State | Evidence at that baseline |
| --- | --- |
| Implemented | Public runtime v1 and native runtime v2 contracts, raw/evidence packages, bounded lifecycle handling, API-boundary gates, and deterministic native snapshot behavior are present. |
| Published module | The newest tag at the inspected baseline is [`v0.1.35`](https://github.com/Project-Helianthus/helianthus-eebusreg/tree/v0.1.35). It predates the native runtime v2 development baseline, so a tag or downstream module pin must not be treated as current `main`. |
| Offline-tested | Repository CI, API-surface gates, deterministic fixtures, fake peers, and replay-based interoperability checks exercise the code without a device. The clean-checkout commands below are the reproduction path. |
| Declared from the recorded revisions | Implemented use cases are declared from the SHIP, SPINE and use-case revisions that the [eeBUS normative source ledger](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/protocols/eebus-normative-source-ledger.md) records (SHIP 1.0.1 is the declared SHIP revision; SHIP 1.1.0, SHIP Pairing Service 1.0.0, SPINE 1.3.0 and the listed use-case families are recorded there). Downstream pages map from these declared revisions. This is not a certification or conformance claim. |
| Candidate | The [native runtime v2 documentation](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/api/_candidate/msp-138-native-runtime-exposure-v1.md) is explicitly a candidate. |
| Hardware-test-ready (recorded level) | No public record at this baseline establishes a complete exact-device procedure, integrated candidate, prerequisites, and acceptance evidence. The public G17/G19 design remains pending live validation. This level is recorded beside the declared support and conditions neither definition, implementation, mapping, publication nor promotion. |
| Physically verified (recorded level) | **Unknown.** Offline tests, a discovered peer, a successful build, or an implementation dependency do not establish device qualification or physical verification. An on-device observation is recorded as this level and conditions neither definition, implementation, mapping, publication nor promotion. |

Implemented, published, offline-tested, hardware-test-ready, and physically
verified are recorded levels, and the declared-revision row states the support
that mapping uses. None of them implies certification, conformance, packaging,
installation, or exact-device support; such a claim is made only by the
operator.

## Public Source And Documentation Boundary

Use these public documentation branch references (their contents can change):

- [eeBUS normative source ledger](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/protocols/eebus-normative-source-ledger.md): the SHIP, SPINE and use-case revisions recorded there declare the mappings; dependency declarations are not normative-source evidence.
- [SHIP/SPINE overview and pending G17/G19 gates](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/protocols/ship-spine-overview.md): public derived architecture and the pending live boundary.
- [stable eeBUS runtime v1 reference](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/api/eebusruntime-v1/reference.md): the published v1 API record.
- [native runtime v2 candidate](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/api/_candidate/msp-138-native-runtime-exposure-v1.md): direction and publication boundary, explicitly not a stable normative record.
- [eeBUS documentation contribution policy](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/development/contributing.md): provenance classes, redaction, canonical paths, and restricted-source quarantine.

Do not copy protected specifications, schemas, tables, screenshots, or
restricted paraphrases into code, tests, issues, pull requests, or review
comments. Record independently publishable facts with their evidence and
uncertainty in the canonical docs repository.

## Portal Participation Contract (PORTAL-05)

Issue [#137](https://github.com/Project-Helianthus/helianthus-eebusreg/issues/137)
adds the typed `eebusruntime` contract
[`ParticipationContractV1`](./participation_contract_v1.go), with pure validators
and the [`ParticipationDriverV1`](./participation_driver_v1.go) extension hook.
This is a contract publication in source, not an implemented Portal workflow,
runtime adapter, binding executor, persistence backend, or physical qualification.
Gateway PORTAL-03 consumes the hook after its generic configuration foundations.
It must not decode SHIP/SPINE or bypass accepted semantic producers/bindings.

The runtime boundary remains this repository's responsibility; its internal
facade composes `helianthus-eebus-go` and the SHIP/SPINE dependencies. Gateway
owns Portal composition, HTTP authorization, versioned atomic configuration
storage, edit conflicts and package restart coordination. The native owner
keeps protected participant identity, peer trust, negotiated permissions and
native evidence; the existing semantic producer owns promotion/selection and
projection assessment. This contract references that producer's selected result;
it neither defines universal semantic types nor replaces accepted consumer work.
No implementation of `ParticipationDriverV1` is supplied by existing constructors.
Canonical API documentation still belongs in `helianthus-docs-eebus`: publish the
matching reference there and reconcile the accepted producer/binding adapter
before Gateway integration merges. This source contract and its fixture tests
do not close that documentation or integration gate.

### Typed Contribution And Ordinary Workflow

`ParticipationConfigurationV1` contains a version, monotonically increasing
saved revision, stable local participant reference, enable flag, one explicit
listener (interface and unicast address/port), discovery preference and selected
`ParticipationBindingV1` records. One listener matches current `Config`;
additional listeners are unsupported. Discovery is bounded by the native owner
and current runtime allowlists; enabling discovery grants neither trust nor
control and never creates bindings automatically. Unknown peers remain candidates.
A driver must validate the listener against available interfaces and exposure
policy before applying it. The pure validator checks shape, not machine availability.

The Portal presents enable/listener/discovery settings, the existing native
trust/discovery inspection, compatible promoted capability choices, and then
participant/capability/direction/permission for each selected binding. The
operator reviews the exact configuration delta before applying sensitive changes.
`send` means local capability to the selected peer capability; `receive` means
the reverse. For `control`, a `send` binding permits the local participant to
control the selected peer capability; a `receive` binding permits the selected
peer to control the bound local capability. A receive grant does not authorize
Portal to issue control to that peer. The native owner checks the actual actor/
feature roles and target policy for either direction. Both sides use stable
references; the local participant is in the configuration. `observe` and
`control` are separately selected permissions; control can never be inferred from observation, a functional mapping or peer trust.

References (`LocalParticipant`, peer, capabilities, selection and binding ID)
are owner-allocated opaque 128-bit tokens encoded as 32 lowercase hex characters.
They must not encode or derive from a device fingerprint, SKI, serial, address,
discovery order or display name. The owner durably resolves them to native
identity/capability and the established semantic selection, and reserves deleted
IDs against reuse. Portal handles from `AdminV1` are short-lived authority handles,
not persistent references: reacquire them from a fresh native admin snapshot.
Exact selected identity and capability compatibility must be rechecked on use.
Persisting a token without the owner's durable resolution is an incomplete setup,
which stays configured/error and cannot be silently repaired by choosing a peer.

`ParticipationDriverV1.Participation` supplies `Configuration` (saved intent),
`AppliedConfiguration` (the independent applied snapshot), `AppliedRevision`,
a capture time and the observed listener/binding states. A null applied snapshot
requires revision zero and means no configuration has been applied. A non-null
snapshot must identify the same local participant and match `AppliedRevision`;
it may be older than the saved revision during pending or failed application.
Equal revisions must describe equal configurations, with binding/permission
order ignored. Reusing a binding ID for a different target is invalid even while
saved and applied revisions differ.

The observation collection preserves the union of saved and applied binding IDs,
including unavailable peers and bindings removed from saved intent but still
operating. Each observation carries `ConfigurationRevision`: use the applied
revision and its binding identity whenever that ID remains applied, otherwise
the saved revision for a saved-only binding. Saved-only observations cannot
report active operation, native negotiation or a grant. Each configuration is
bounded at 256 bindings; their union is bounded at 512 observations. Portal must
show pending changes beside the actual applied listener/identity/permissions,
rather than relabel an older operating revision as configured. `OperatorAdmin`
supplies existing `AdminV1` for bounded discovered/candidate/trusted/connected views,
selection, connect/confirm, cancel, retry and untrust. Trust action preconditions,
PIN privacy, observation expiry and native identity checks remain those of
`AdminV1`; Portal adds no parallel trust database or HA session contract.
HTTP/Ingress authentication does not establish native eeBUS trust.

`ApplyParticipation` takes the complete candidate configuration and existing
`MutationPreconditionV1` (native expected state revision and idempotency key).
The request is an in-process contract: its embedded `MutationPreconditionV1`
intentionally inherits the admin serializer that refuses JSON output; it defines
no public JSON request shape. Gateway checks its saved-revision conflict first;
the driver checks native state preconditions and the immutable binding targets.
All new driver calls must have a context deadline of at most 30 seconds; timed-out application returns an
explicit recovery/error result and requires fresh inspection before retry.
Idempotent retries reuse the key and identical payload, never launch competing
apply operations. Error text is a fixed safe category, never a native payload.
`ParticipationApplyResultV1` identifies native state revision, applied revision,
state and failure. Its validator requires a nonzero native state revision,
known state/failure categories, a failure exactly when state is error, and a
nonzero applied revision for an active result. An error result may retain the
previous applied revision: the failed attempt's error and the older runtime's
active observations are separate facts. Any result used for display must pass
validation; a boundary error with no valid result requires fresh inspection.
Returning from a call is not evidence that a device operated.
Gateway saves atomically only after validation, retains the previous valid
configuration on save failure, and displays a saved but unapplied revision after
apply failure. Native persistence and generic configuration persistence are not
assumed to be one transaction: interrupted application is reconciled explicitly.

### Trust, Mapping, Permission And Observed State

| State | Meaning and required display |
| --- | --- |
| `configured` | Desired binding is saved; operation has not been established (including disabled or restart-pending configuration). |
| `offline` | The bound participant is unavailable; saved identity, capability, permission and last evidence remain visible with age. |
| `incompatible` | Native capability/version/direction compatibility is negatively established; control is unavailable. |
| `active` | The observation references an enabled applied revision; listener/peer are available, peer is trusted, capabilities are compatible, the selection is declared from the recorded revision and bound at runtime (admission `qualified` or `promoted`), and native negotiation is established. Saved changes can remain pending or failed. A projection loss is reported with its value and blocks neither active state nor control. |
| `error` | Listener, persistence, authorization, negotiation or recovery failed; the safe failure category and control outcome are visible. |

Compatibility is explicitly `unknown`, `compatible` or `incompatible`; admission
is `unknown`, `candidate`, `qualified`, `promoted` or `unsupported`. The driver
reports the producer's current admission for the observation revision's selection,
rather than elevating a candidate because it was selected in the UI. `qualified` and
`promoted` both mean the selection is declared from the recorded revision and bound at
runtime; a hardware test is recorded beside either and never changes it. False/unknown trust,
availability or negotiation never establishes active operation. Inspection uses
current capture time plus retained native evidence; a partial read failure must
preserve each valid field and mark affected observations unavailable/stale.
An observation for a removed saved binding remains visible until native removal
is applied; saving removal alone cannot hide a still-operating binding.

`Granted` reports the native negotiated subset of the observation's applied
permissions; active operation requires at least one such grant. A still-held
control grant during pending revocation is reportable without restoring its
eligibility. `ValidateParticipationControlV1` additionally requires enabled saved
intent, presence of the same stable binding in that intent, and saved control
permission. Saved removal, revocation or disable therefore rejects control even
while the older listener/binding can truthfully remain observed as active.
`ValidateParticipationControlV1` is a pure eligibility check, not authorization
or dispatch. The actual native control owner must also require authenticated
operator authority, current promotion and compatibility, a fresh non-expired
observation, saved control eligibility, and its existing mutation/read-token/
connection-generation preconditions. It does not require action-time confirmation
for the exact target/direction/operation of a paired production write such as the
LPC limit; a write by an agent or a test on a real installation still needs the
operator's word. A stale snapshot or a saved control permission alone never suffices. Incoming
peer control is subject to the same explicit target policy. No new generic
control endpoint or executable command is defined here. A retained control outcome
is historical, not a current grant. Accepted control means peer acceptance only,
not verified effect; rejected or uncertain control is an error with `rejected` or `outcome_unknown`, never successful operation.

A binding selects one versioned common catalog member on a canonical resource.
The selection includes the resource ID, element ID and version, and the pack ID
and version for a pack-owned element. The validator checks catalog membership
and resource ID syntax. A live driver resolves that resource in its installation
before applying the binding.

`ParticipationProvenanceV1` retains the existing redacted evidence envelope
(capture/data timestamps, object digests and validated content hash) and observed
SHIP transport/SPINE data-model versions (null means unknown).
A null envelope represents unavailable evidence; active state requires a hashed
envelope. Evidence/loss collections are bounded at 256 records. Native
snapshots and the existing protected admin views retain full native detail under
their own authorization/redaction boundary. A non-null `Losses` array is the
producer's assessment for a declared target: empty means assessed with no
reported loss, while null means unassessed. Each loss names the target and its
version, a native observation path, and an `omitted`, `transformed` or `unknown` code. An unassessed, unknown or
absent loss report is kept with its value and blocks neither the active state nor
control eligibility; a loss whose `ControlSafe` is false is reported and does not
condition control eligibility. `ControlSafe` comes from the owning qualification,
never a Portal checkbox. Version labels, references and fixture values are not
normative specification or device compatibility evidence.

### Disable, Removal, Restart And Recovery

Disabling participation stops discovery/listening and new negotiations/control,
cancels outstanding work, and closes native sessions within the apply deadline.
It retains protected local identity, trusted peers, binding IDs and configuration
preferences. The existing disabled runtime accepts only empty `Config`: an
adapter applies that shape, keeping the saved participation settings separately;
re-enabling constructs a fresh runtime with the retained native state root.
Disable failure is an explicit error; it never reports the listener stopped
without observation. Disabling discovery alone does not untrust existing peers.

Removing a binding revokes its functional permission and cancels its in-flight
work before reporting removal applied; it does not untrust its peer or reset
local identity. Untrust is the separate confirmed native `AdminV1` action: it
invalidates grants and suspends all affected bindings without deleting their
saved records. Replacing a target, direction or selection requires a new binding
ID and an explicit reviewed delta. An identity reset is a separate authorized
operation, outside ordinary participation configuration; it cannot happen as a
side effect of disabling or deleting the last binding.

Restart/reconnect reloads the versioned saved bindings and the owner's durable
reference/trust resolution before negotiation. It preserves target identity and
selection, but recomputes availability, admission, compatibility and grants from
fresh evidence. No prior `active` flag or permission grant is restored as
operating authority. An unavailable/changed peer remains offline/incompatible;
neither name matching nor discovery can reassign it. Failed apply/recovery keeps
last-known-good fields and native identity; use at most one in-flight apply and
three context-bounded attempts per operator request, then surface an error and
require explicit retry. Fresh inspection must retain the last applied snapshot
and still-held grants after failed/timed-out application; it does not turn them
into permission under the latest saved intent. No background recovery may restore
control eligibility after a saved revocation, removal or disable. The validators enforce shape, state prerequisites
and immutable targets; fixtures demonstrate persistence round trips and negative
states only. Real atomic storage, timeout/cancellation, tombstones, cross-owner
reconciliation and physical effects remain implementation/integration gates.

## Portal Page Of A Hosted Peer

`Factory.PortalContribution` in [`driver`](./driver/peer_factory_portal.go)
returns the read-only Portal page of one planned instance in the gateway's
[contribution format v1](https://github.com/Project-Helianthus/helianthus-gateway/blob/main/docs/architecture/portal-driver-contribution-contract-v1.md).
The instance key is the contributing driver's identity, so two instances have
two pages. The format permits valid UTF-8 of at most 128 code points for an
identity. An instance whose key does not fit still runs, but it has no page and
the call returns an error: a replacement identity could equal the key of another
driver's instance. The page declares the charger quantities this driver can publish,
grouped by charging point, connector, phase, charging session and vehicle. Each
field names its SemReg definition, service, read capability and unit. A group's
`resource_context` is a resource kind, not a resource identifier.

The page holds no resource and no value, and does not change with the peer. The
host selects both from its semantic read. An absent, unpaired or withdrawn peer,
and a peer without a charger, therefore leave the page without values. Two
connectors are two resources of one group. States and texts, such as the
charging state, are not on the page because the format requires a unit on every
field. An instance this factory did not plan returns an error.

The page alone does not make the values appear in a host. The driver publishes
no read service or read capability instance, and no relation from a charging
station to its charging points or connectors, because a peer does not state that
relation. A host that selects by lens and capability must resolve both itself.

## Reproduce From A Clean Public Checkout

### Prerequisites

- Git and public HTTPS access to GitHub and the Go module proxy;
- Go 1.22 or newer; and
- a working C toolchain for race-enabled tests, plus Bash and either `shasum`
  or `sha256sum` for complete local CI.

Docker is used only by the hosted build-container proof. No private Go module,
Git credential, eeBUS device, network discovery, pairing action, or local
workspace file is required.

Clone the development branch (its contents can change):

```bash
git clone https://github.com/Project-Helianthus/helianthus-eebusreg.git
cd helianthus-eebusreg
git rev-parse HEAD
```

Keep the last command's output in the private review record when validating a specific checkout.

Build every package:

```bash
GOWORK=off GOTOOLCHAIN=local go build ./...
```

Expected result: exit status zero and no output.

### One Read-Only Native Example And One Negative Case

Run two existing synthetic tests:

```bash
GOWORK=off GOTOOLCHAIN=local go test -race . ./eebusraw \
  -run '^(TestNativeSnapshotV2PreservesNativeRuntimeAndRawPayload|TestIdentityDocumentV1RejectsMalformedDigests)$' \
  -count=1
```

Expected result: one `ok` line for the root `eebusruntime` package and one for
`eebusraw`.

[`TestNativeSnapshotV2PreservesNativeRuntimeAndRawPayload`](https://github.com/Project-Helianthus/helianthus-eebusreg/blob/main/native_snapshot_v2_test.go#L9)
constructs a synthetic read-only snapshot and proves that native runtime
identity, service identity, an integer, and a floating-point value survive the
public contract without being replaced by a semantic value.

[`TestIdentityDocumentV1RejectsMalformedDigests`](https://github.com/Project-Helianthus/helianthus-eebusreg/blob/main/eebusraw/identity_test.go#L434)
is the fail-closed negative case. It supplies malformed identity and evidence
digests and requires validation to reject every case. Invalid evidence cannot
be promoted into a native identity document.

These are synthetic public fixtures. They contain no device identifier,
credential, pairing material, private capture, or physical-device claim.

### Complete Local CI

```bash
./scripts/ci_local.sh
```

Expected result: terminology, toolchain/module, API-boundary, negative API
smoke, formatting, vet, build, and complete race-enabled tests all pass, ending
with successful package results. Hosted CI also runs an isolated Go container
proof and publishes an exact-source API-surface attestation.

When reproducing the hosted Go 1.22 lane with a Go 1.22 toolchain, use:

```bash
HELIANTHUS_EEBUSREG_MAX_GO_VERSION=1.22 GOTOOLCHAIN=local ./scripts/ci_local.sh
```

### Interoperability And Conformance Boundary

The repository's deterministic fake-peer and replay contract can be run with:

```bash
GOWORK=off GOTOOLCHAIN=local go test -race ./internal/eebusinteropsmoke -count=1
```

Expected result: the package reports `ok`. This is an offline interoperability
contract, not a normative eeBUS conformance or certification suite. No
normative conformance command is declared here. A conformance command would need,
beyond the revisions recorded in the source ledger, a conformance suite and its
pass criteria for the declared use cases; mapping does not wait for one. G17/G19
live evidence, device access, pairing, deployment, and writes are outside these
commands.

## Contributing

1. Read [`AGENTS.md`](./AGENTS.md), the canonical [eeBUS docs contribution
   policy](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/development/contributing.md),
   and the [organization contribution guide](https://github.com/Project-Helianthus/.github/blob/main/CONTRIBUTING.md).
2. Open one scoped issue, then create `issue/<number>-<slug>` from current
   `origin/main`.
3. Put native identity, qualification, evidence, and runtime-contract changes
   here. Put reusable protocol facts and evidence in `helianthus-docs-eebus`.
   Put canonical cross-protocol types in `helianthus-semreg`, composition in the
   Gateway, and presentation behavior in the consuming repository.
4. Add RED-first tests for protocol, lifecycle, persistence, recovery,
   concurrency, or safety behavior. Preserve partial valid state and fail
   closed on unknown or malformed evidence.
5. Run `git diff --check`, focused tests, and `./scripts/ci_local.sh`. State the
   documentation, interoperability, conformance, smoke, and live-action gate
   status in the pull request.
6. Resolve P0-P2 findings and obtain a fresh exact-HEAD review before squash
   merge. Triage P3/P4 explicitly.

Reads and discovery must be bounded and allowlisted. A public contract or
fixture does not authorize a live read, pairing attempt, trust change, write,
deployment, credential use, or device action.

### Security Reports

Do not put a vulnerability proof, credential, pairing material, device
identifier, private address, or capture in a public issue. If GitHub shows a
private **Report a vulnerability** control under the repository's Security
tab, use that channel. If it is unavailable, open a public issue containing
only a request for a private maintainer contact channel and no sensitive
technical detail. Ordinary non-sensitive defects may use the public issue
tracker.

At this baseline the repository publishes no separate verified security
contact or `SECURITY.md`; do not invent an address or treat a public issue as a
private channel.

## Licenses

The code in this repository is available under the [MIT License](./LICENSE).
Dependencies retain their own licenses and notices. Canonical eeBUS docs use
their declared AGPL-3.0-only implementation-policy lane or CC0-1.0 independently
publishable-facts lane; those documentation licenses do not grant rights in
third-party specifications, trademarks, patents, firmware, private captures,
or confidential material.

## Protected-store capability diagnostics

This repository-local runbook interprets existing offline diagnostics; it does
not establish eeBUS protocol facts or device qualification. The bridge logs
`filesystem_capability_unavailable` with a bounded `capability` field on failed
open/reload ([association_bridge.go](./internal/eebusstore/association_bridge.go)).
The complete category mapping is `capabilityCategory` in
[outcome.go](./internal/eebusstore/outcome.go). Categories name failed checks,
not a kernel cause or a repair prescription.

The checks below are implemented in [filesystem.go](./internal/eebusstore/filesystem.go)
(`probeCapabilities`, `probeDirectory`, descriptor validation and file creation),
with bootstrap admission in [store.go](./internal/eebusstore/store.go).

| Category | Source operation(s) and check |
| --- | --- |
| `backend_selection` | `select_backend`: native backend unavailable or missing. |
| `backend_policy` | `probe_backend_policy`: policy hook or filesystem-policy check fails. [Linux policy](./internal/eebusstore/backend_policy_linux.go) checks filesystem type against ext-family, XFS, Btrfs and overlayfs; [Darwin policy](./internal/eebusstore/backend_policy_darwin.go) requires APFS. Passing this check alone proves no other capability. |
| `stable_identity` | `root_identity`, `lock_identity`, `stat_object`, `stat_created_object`, `resume_bootstrap`, `probe_stable_identity`: descriptor/stat identity availability or consistency; the probe requires nonzero directory device/inode identities on the same device, distinct file identities and matching descriptor/path identities. |
| `atomic_replacement` | `probe_atomic_replacement`: hook, descriptor-relative `Renameat`, reopening, replacement identity and payload verification. |
| `process_lock` | `probe_process_lock`: hook, contender open, exclusive nonblocking `Flock`, and contention returning `EWOULDBLOCK` or `EAGAIN`. |
| `nofollow_create` | `probe_nofollow_create`: temporary symlink setup and hook, then `Openat` with `O_NOFOLLOW` must reject the symlink with `ELOOP`. |
| `file_fsync` | `probe_file_fsync`: hook or probe file `Sync`. |
| `directory_fsync` | `probe_directory_fsync`: hook or probe directory `Sync`. |
| `acl_inspection` | `inspect_acl`, `probe_acl`: additional-access inspection cannot be completed (or the probe hook fails). See [Linux inspection](./internal/eebusstore/acl_linux.go) and [Darwin inspection](./internal/eebusstore/acl_darwin.go) (the [non-cgo variant](./internal/eebusstore/acl_darwin_nocgo.go) cannot inspect ACLs). Successfully detecting additional access instead yields `permissions_rejected`. |
| `cleanup` | `probe_cleanup`: hook, unlink, directory synchronization or verification that probe artifacts are absent fails. Cleanup failure takes precedence over an earlier probe failure. |
| `file_create` | `probe_create`: temporary-name generation, exclusive no-follow creation, descriptor validation or exhaustion of 16 collision attempts fails. |
| `file_close` | `probe_close`: closing the probe target fails. |
| `file_write` | `probe_file_write`: writing the synthetic probe payload fails. |
| `temporary_name` | `random_temp_name`: random temporary-name generation outside the probe-create wrapper fails. |
| `unknown` | Any unmapped operation or diagnostic without a matching typed capability error. Report UNKNOWN; do not infer a cause. |

### Collecting bounded offline evidence

Run only the existing synthetic-fixture tests in an isolated checkout, with no
production store, device or credentials. The focused command is:

```sh
go test -count=1 -timeout=2m ./internal/eebusstore -run '^TestCapabilityDiagnostic'
```

[capability_diagnostic_test.go](./internal/eebusstore/capability_diagnostic_test.go)
covers injected categories, non-probe mappings and unknown handling, successful
bridge behavior, cleanup precedence with published bytes preserved, and a
read-only synthetic directory. Its injected failures are expected assertions;
a passing test is not an observed runner capability failure. Record any existing
platform/root-dependent test skip as unverified coverage, never as a capability
pass. Build/tool/environment errors are likewise not diagnostic categories.

For a handoff, transcribe only the fixed outcome/category (when actually
observed) and test PASS/FAIL result; inspect output locally rather than publishing
raw logs. Exclude roots, paths, nested causes, timestamps, identities and store
contents. Synthetic example: `outcome=filesystem_capability_unavailable,
capability=file_create; test=PASS (injected fixture)`. If no category was
observed, record `capability=unknown` and diagnosis UNKNOWN; do not manufacture
one from a test name or filesystem type.

Capability unavailable means admission could not prove a required filesystem
property; it does not establish corrupt protected state. Separate outcomes such
as `malformed_state`, `no_valid_manifest` or `no_valid_current` concern state
validation and must retain their own classification. A failed preflight admits
no state. Preserve existing published bytes and last-known-good evidence; do
not delete/reinitialize the store, relax permissions, substitute a backend or
bypass a check. The diagnostic intentionally discards nested causes.

### Protected-store host requirements

A protected store is admitted only on a host whose store-root filesystem passes
every check in the table above: a native Linux or Darwin backend, an admitted
filesystem type (Linux ext-family, XFS, Btrfs or overlayfs; Darwin APFS),
stable device/inode identities, descriptor-relative atomic rename, exclusive
`flock` with contention reporting, `O_NOFOLLOW` symlink rejection, file and
directory `fsync`, completed additional-access (ACL) inspection, exclusive
no-follow creation and verified cleanup. These are production admission rules;
there is no relaxed mode and no fallback backend.

The package test suite needs the same capabilities for the filesystem behind the
test temporary directory, because every store fixture lives there. Before the
first store-backed test, the suite runs the preflight once against a private
directory under that temporary directory and removes it again
([preflight_capability_test.go](./internal/eebusstore/preflight_capability_test.go)).
On a host that lacks a capability, each store-backed test is skipped with a
reason of the form `protected store filesystem preflight reported
filesystem_capability_unavailable: missing capability <category>` naming one
category from the table; tests that inject failures without a store do not
depend on the host and still run. Any other preflight outcome, or a preflight
that cannot be set up, fails the suite instead of skipping. A skip is unverified
coverage on that host, never a capability pass; fix the runner (or point the
test temporary directory at a capable filesystem) rather than treating the skip
as green.

For the remaining runner investigation in [#140](https://github.com/Project-Helianthus/helianthus-eebusreg/issues/140),
the missing evidence is an actual failing runner's bounded outcome/category and
current offline test results, followed by separately authorized validation of
any proposed remediation on that runner. Local or injected success does not
supply that evidence. Kernel cause and runner repair remain UNKNOWN. The
runbook child [#148](https://github.com/Project-Helianthus/helianthus-eebusreg/issues/148)
and the named skip above change no runtime/security behavior; the skip reports
the category on such a runner.

Snapshot structural JSON uses `use_cases` in native, raw and redacted views.
Consumers adopt this contract in one coordinated wave. See the public
[naming contract](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/architecture/naming-contract.md)
and [announcement](https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/CHANGELOG.md).
Native object keys and Go `UseCases` members retain their existing spelling.

### Snapshot node identity basis

Device, entity and feature identifiers rest on an identity basis that survives
a certificate replacement. The SKI is never part of it and stays a trust record
(pairing, session remote, service and local identity). Native runtime v2 exposes
the basis through `NativeDeviceV2.IdentityBasis`, `EntityIdentityBasis` and
`FeatureIdentityBasis` as a `NativeIdentityBasis`; the redacted snapshot
derives each masked identifier from the basis and carries the node kind as its
identifier kind.

| Node kind | Identity basis | Redacted identifier kind |
| --- | --- | --- |
| Device | The SHIP identifier when one is reported (source `ship_id`); otherwise the source is `unresolved` and the basis is the native device address. | `device` |
| Entity | The basis of its device and its SPINE entity address path. | `entity` |
| Feature | The basis of its entity and its feature address. | `feature` |

Building a redacted snapshot fails when two devices share one basis or when an
entity or feature cannot be placed under exactly one device. Use-case claims and
services keep the `peer` identifier kind; sessions keep `session` and
`remote-ski`.

Raw v1, the redacted snapshot and native runtime v2 validate containment under
one rule: an entity names its device and, when nested, its parent entity of the
same device (`parent_entity_address`, or `parent_entity` in the redacted view);
a feature names its entity; a use-case claim names its scope as a device,
optionally narrowed to an entity and then a feature (`device_address`,
`entity_address`, `feature_address`, or `scope` in the redacted view).
Dangling, duplicate and ambiguous endpoints and parent cycles are rejected. A
claim's context address is kept as reported and never places the claim; a raw
claim that reports no scope stays at the top level of the redacted view. How
these native relations map to the common graph is not decided here.
