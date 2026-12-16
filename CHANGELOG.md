# Changelog

All notable changes to XuiFactor are documented in this file.

## v0.7.0 - Stable

### Added

- Optional transparent Xray gRPC shim (`factor shim enable`, `factor shim disable`, `factor shim status`) for exact per-inbound factoring when one email is attached to multiple inbounds with different factors on a single server.
- In-memory Xray config rewriting (`api.listen` moved to a private `0600` Unix socket, `xf1.<base64url(tag)>.<email>` internal labels) without modifying `3x-ui`, `/usr/local/x-ui/bin/config.json`, `/etc/x-ui/x-ui.db`, share links, or the real Xray binary.
- Full gRPC wire proxy for Xray `StatsService` (supporting modern 3x-ui monotonic `Reset=false` polling and `Reset=true`) and `HandlerService` (`AddInbound`, `AlterInbound` `AddUser`/`RemoveUser`, `GetInboundUsers`), preserving all protocol credentials byte-for-byte.
- Atomic local policy snapshot sync from daemon ticks (`/run/xui-factor/shim-policy.json`), automatic duplicate-factoring prevention on local inbounds while keeping remote node attribution (`node_client_traffics`) active on Master+Node panels, and automatic shim teardown in `scripts/uninstall.sh`.

### Changed

- Release metadata, package examples, and workflow defaults updated to v0.7.0.

## v0.6.2 - Stable

### Added

- Per-node traffic attribution on 3x-ui master panels using `inbounds.node_id` and `node_client_traffics`. Inbound scopes and inbound-scoped single-user rules on distinct nodes no longer conflict with each other and factor each node's delta (and local Master traffic) independently without cross-node leakage.
- `xui_factor_rule_client_nodes` metadata table storing per-node baselines and fractional remainders, with automatic one-time baseline seeding on upgrade and cleanup pruning.
- `multi_inbound_policy` configuration option (`skip` by default, `min`, or `max`) for clients shared across multiple inbounds with different effective factors on the same physical host. Under `skip`, conflicting multi-inbound clients are protected from unintended factoring and reported clearly by `doctor`, `status`, `explain`, `report`, and `audit`.

### Changed

- `explain`, `status --clients`, `status --effective`, and `report` evaluate decisions per physical host (`local` or `node <id>`), showing exact per-node factors and reporting multi-inbound conflicts clearly.
- Release metadata, package examples, and workflow defaults updated to v0.6.2.

## v0.6.1 - Stable

### Added

- Automatic SQLite `XUI_DB_FOLDER` discovery from the process environment and panel service environment files (`/etc/default/x-ui`, `/etc/conf.d/x-ui`, `/etc/sysconfig/x-ui`). Explicit `database_path` and `--database` keep precedence, and the default config leaves `database_path` unset so relocated SQLite panels work out of the box.
- Panel maintenance coordination for both backends: on PostgreSQL, write transactions and write probes acquire the panel's shared maintenance advisory locks and refuse writes while `xui_maintenance.restore_pending` is set; on SQLite, write transactions join the panel's `.maintenance-lock` file when present without creating it.

### Fixed

- Factored counters now cap `up + down` at 3x-ui's `TrafficMax` (`9_000_000_000_000_000_000`), splitting remaining headroom proportionally when needed so SQLite `up + down` never overflows to `REAL` and a single near-cap client cannot abort ticks for other clients.
- Reconcile now orphans active single-user rules whose client has been detached from all inbounds (its `client_inbounds` rows were removed while `clients` and `client_traffics` remain).

### Changed

- Verified against 3x-ui v3.12.0 on both SQLite and PostgreSQL.
- Release metadata, package examples, and workflow defaults updated to v0.6.1.

## v0.6.0 - Stable

### Added

- First stable release for 3x-ui 3.x with SQLite and PostgreSQL panels; v0.6.0 release notes cover the upgrade from v0.4.0 and from v0.5.0-beta.
- Short `factor` command. Install and update link `/usr/local/bin/factor` to the `xui-factor` binary, and uninstall removes the link; an existing `factor` that belongs to something else is left untouched. Calls that start with a number, such as `factor 42`, go to the coreutils `factor` command. Help, hints, and documentation use `factor`.
- 3x-ui master and node support. On a master, XuiFactor factors local traffic and the node deltas the master merges, once. On a panel managed by a master (a master pushed client usage within 24 hours), ticks are refused so node traffic is not factored twice; `factor_on_managed_node` allows them when the master does not factor the same clients.
- `doctor` reports the panel role (`standalone`, `master` with its enabled node count, or `node`) and warns on a managed node.
- `tick` reports `deferred` clients.

### Fixed

- PostgreSQL ticks no longer abort or deadlock when the panel writes traffic at the same moment, including the master's node traffic merge, which locks rows in snapshot order. The tick locks each traffic row before computing its factor and skips a row the panel holds; that client is deferred to the next tick with its baseline unchanged, so no traffic is lost and the panel's own transactions are never chosen as deadlock victims.
- A tick error that repeats is logged once instead of every poll interval, followed by `tick: recovered`.
- Auto backend detection now matches the panel: PostgreSQL is selected only when `XUI_DB_TYPE` asks for it, so a leftover `XUI_DB_DSN` on a SQLite panel is ignored, and a `database_dsn` in the config file takes precedence over the panel environment.
- An unknown `database_backend` value is rejected instead of silently falling back to SQLite.
- `doctor`, `report`, and the daemon log redact the password of URL DSNs without a host, such as `postgres://user:pass@/x-ui?host=/run/postgresql`.
- The installed systemd unit is identical to the packaged `systemd/xui-factor.service`. Database detection reads the panel environment file directly, so the unit does not import it.
- A persistent scope that cannot enroll a client owned by another rule records the skip once instead of on every tick. Overlapping inbound scopes previously added an audit event per client every poll interval and logged a tick summary each time.
- `unexclude` refreshes baselines from the current counters, so traffic from the excluded period is not factored by the next tick.
- `pg_dump` backups honour quoted `sslmode` and `sslrootcert` values in keyword DSNs.

### Changed

- Read-only commands open PostgreSQL in a read-only session. Every PostgreSQL session sets `lock_timeout` from `busy_timeout` at connect time and identifies itself as `application_name=xui-factor`.
- Schema validation also checks the `clients` and `client_inbounds` columns XuiFactor reads.
- `traffic_applied` audit events record `extra_up` and `extra_down` only; report traffic impact sums both fields.
- The installer creates `/etc/xui-factor/config.json` with mode `0600`, because `database_dsn` can hold a password. Existing config files keep their mode.
- `backup` prints a `pg_restore` hint on PostgreSQL, and CLI help describes `backup` and `reconcile` for both backends.
- Release metadata, package examples, the README status badge, and release workflow defaults point to v0.6.0 stable package names.
- `make verify-installers` checks that the installed unit matches the packaged unit and that the new config file is private.
- Regression tests cover concurrent panel writes on PostgreSQL, read-only PostgreSQL sessions, auto backend detection, hostless DSN redaction, one-time skip auditing, `unexclude` baselines, panel role detection, and the managed node guard.

### Safety

- No traffic counters are modified by migrations. The metadata schema version stays at 3.
- The documentation now states that renaming a client in the panel is treated as a different client; rules, excludes, and overrides do not follow a rename.

## v0.5.0-beta - Unreleased

### Added

- 3x-ui 3.x support: schema validation targets the `clients` and `client_inbounds` tables, and inbound scoped commands resolve membership through that authoritative link instead of the stale `client_traffics.inbound_id` pointer.
- PostgreSQL backend: `database_backend` and `database_dsn` config keys with `XUI_DB_TYPE` and `XUI_DB_DSN` fallbacks, plus a packaged service environment file for automatic detection on panels running PostgreSQL.
- Reconcile follows a replaced traffic row to the current row by email: rules re-link (`client_relinked` audit event), active excludes and overrides move onto the current row (`policies repaired`), and stale duplicate policy rows are retired. Re-issued excludes or overrides update the moved row instead of duplicating. Missing rule clients whose row returned are revived.
- `doctor` reports the active database backend, redacts DSN passwords, and probes write access; `backup` uses `pg_dump` on PostgreSQL and writes `.dump` files.
- Database auto-detection reads the panel service environment file directly (`/etc/default/x-ui`, `/etc/conf.d/x-ui`, or `/etc/sysconfig/x-ui`), so one-off commands resolve a PostgreSQL panel without extra configuration; the packaged service imports all three distro layouts.
- PostgreSQL integration tests run in CI against a service database.

### Changed

- Requires 3x-ui 3.x. Legacy databases that still carry `client_traffics.all_time` are rejected with an upgrade hint.
- Client identity is traffic id plus email; the inbound pointer in `client_traffics` is selection metadata and drift is adopted rather than treated as missing.
- The `all_time` counter tracking was removed together with the metadata columns that stored its baselines (metadata schema version 3).
- Duplicate active excludes or overrides left by the previous inbound-keyed identity are disabled by the metadata migration, keeping one active row per client.
- Backups on SQLite keep the `.db` file extension; PostgreSQL backups use `.dump`.
- Builds require Go 1.25 or newer.

### Safety

- Upgrade 3x-ui first and let the panel finish its boot migration before upgrading XuiFactor; stop `xui-factor.service` during the panel upgrade.
- PostgreSQL restores use `pg_restore` against a stopped panel and sidecar; SQLite recovery steps are unchanged.
- No traffic counters are modified by migrations, doctor, status, explain, report, audit, reconcile, or cleanup.

## v0.4.0 - Stable

### Added

- First stable release notes.
- GitHub issue templates for bug reports, feature requests, installation/update problems, configuration/server environment issues, documentation issues, and support requests.

### Changed

- Release metadata, package examples, and release workflow defaults now point to v0.4.0 stable package names.
- Documentation was polished for the stable operator workflow across install, update, service lifecycle, policies, explain/status/report/audit, cleanup, and reconcile.
- README status badge now reflects the stable release line.

### Safety

- No runtime factor behavior changes were added in this stable pass.
- Existing migration, policy precedence, package, installer, and read-only command safety tests remain part of the release validation.

## v0.3.5-beta - Unreleased

### Added

- Migration hardening tests for representative older beta metadata schemas.
- Broad CLI smoke coverage across major operator commands before the stable release.
- v0.3.5-beta release notes.

### Changed

- Normal `status` now reports active scopes, active single-user rules, and effective factored clients directly.
- Metadata migration now adds missing columns before creating dependent indexes.
- Metadata migration backfills materialized client inbound and email identity from current 3x-ui rows or rule metadata when upgrading older schemas.

### Safety

- Repeated migrations are no-ops and preserve existing XuiFactor metadata.
- Migration hardening does not modify `client_traffics` counters.
- Read-only command smoke coverage now exercises status, explain, report, audit, doctor, and client status paths.

## v0.3.4-beta - Unreleased

### Added

- `report` command for concise management-level policy, client, metadata, service, and traffic impact summaries.
- Audit filters for event type, email, inbound, rule id, policy id, limit, and relative time windows.
- Traffic impact aggregation from `traffic_applied` events that include extra applied bytes.
- v0.3.4-beta release notes.

### Changed

- Audit output now uses the shared sectioned output style and concise event lines.
- Tick traffic audit events now include inbound and email metadata for forward-looking report and audit filters.

### Safety

- Report and audit are read-only and do not create audit events.
- Traffic impact reporting aggregates existing event metadata without rewriting historical events or modifying counters.

## v0.3.3-beta - Unreleased

### Added

- `explain` command for one-client effective decision inspection.
- `status --effective` summary view for final policy outcomes.
- `status --clients` client-level effective factor view with inbound filtering.
- v0.3.3-beta release notes.

### Changed

- Explain and effective status reuse the policy decision layer used by tick.
- Status client output shows effective factor, source, traffic id, inbound, and state.
- `status --clients` without an inbound filter limits output and prints a hint to avoid noisy terminal output.

### Safety

- Explain and effective status are read-only and do not create audit events.
- Effective views preserve the same precedence order as tick: exclude, override, single-user rule, inbound scope, global scope.
- Effective views do not mutate counters or baselines.

## v0.3.2-beta - Unreleased

### Added

- `override`, `remove-override`, and `overrides` commands for exact-client factor override policies.
- Dedicated `xui_factor_overrides` metadata table using traffic id, inbound id, and email identity.
- Status, doctor, cleanup, and audit support for override policy lifecycle.
- v0.3.2-beta release notes.

### Changed

- Effective policy decisions now apply precedence as exclude, user override, single-user rule, inbound scope, global scope.
- Active overrides replace broader scope factors for the exact client instead of stacking with them.
- Status shows active override counts and policy lines, with scope `effective=` counts adjusted when overrides suppress scope factor ownership.

### Safety

- Enabling, updating, or removing an override refreshes matching active baselines from current counters.
- Removing an override does not retroactively factor traffic that arrived while the override was active.
- Cleanup can prune inactive override metadata after retention and never prunes active overrides.

## v0.3.1-beta - Unreleased

### Added

- `exclude`, `unexclude`, and `excludes` commands for client exception policies.
- Dedicated `xui_factor_excludes` metadata table using traffic id, inbound id, and email identity.
- Status and doctor policy counts for active exclude policies.
- v0.3.1-beta release notes.

### Changed

- Effective policy decisions now include active excludes as the highest-precedence no-factor decision.
- Status shows effective client counts when excludes suppress materialized scope clients.

### Safety

- Excluded clients do not receive factor updates, and suppressed baselines are refreshed from current counters.
- Removing an exclude does not retroactively factor traffic that arrived while the exclude was active.
- Cleanup can prune inactive exclude metadata after retention and never prunes active excludes.

## v0.3.0-beta - Unreleased

### Added

- Internal policy decision foundation for one effective factor decision per client.
- Deterministic precedence for overlapping policy sources: exclude, user override, inbound scope, then global scope.
- Shared CLI output layer for concise sectioned summaries across operational commands.
- v0.3.0-beta release notes.

### Changed

- `status`, `doctor`, lifecycle, bulk, tick, cleanup, reconcile, and backup output now use a cleaner operator-facing format.
- Tick processing now evaluates effective rule ownership before applying deltas, keeping overlapping active metadata from double-applying factors.

### Safety

- Existing persistent scopes, single-user rules, reconciliation, cleanup, and snapshot mode remain compatible.
- Suppressed lower-priority active targets refresh baselines from current counters instead of accumulating retroactive deltas.

## v0.2.3-beta - Unreleased

### Added

- Install and update now enable and start `xui-factor.service` by default on systemd hosts.
- `install.sh` supports `--no-enable` and `--no-start`.
- `update.sh` supports `--no-enable`, `--no-start`, and `--no-restart`.
- Doctor now reports service installed, enabled, and active states separately.
- v0.2.3-beta release notes.

### Fixed

- Update starts the service even when it was previously disabled or inactive, unless explicitly skipped.
- Install and update print service failure diagnostics with `systemctl status` and `journalctl` commands.
- Doctor warns when active rules or persistent scopes require the service but it is not running.

### Safety

- DESTDIR installer runs do not control host systemd unless an explicit test mock is enabled.
- Service lifecycle changes do not touch 3x-ui counters or `/etc/x-ui/x-ui.db`.

## v0.2.2-beta - Unreleased

### Added

- `reconcile` command with dry-run and inbound filtering for legacy active single-user rules.
- Tick-time reconciliation before scope enrollment and traffic factor application.
- v0.2.2-beta release notes.

### Fixed

- Active single-user rules with zero clients, missing clients, mismatched identities, or ineligible disabled clients are reconciled out of the active effective set.
- Normal status now shows only effective active or paused work by default.
- Compatible legacy single-user rules left beside persistent scopes are adopted or superseded without changing traffic counters.

### Safety

- Reconciliation never modifies 3x-ui counters and marks ineffective metadata inactive before any tick updates can run.
- Orphaned legacy rules are retained for audit/status history and are pruned by cleanup retention.

## v0.2.1-beta - Unreleased

### Fixed

- Persistent `enable-all` now consolidates compatible active single-user rules into matching scopes.
- Existing rule-client baselines and remainders are preserved during consolidation.
- Compatible merged rules are no longer active effective rules and can be pruned by cleanup retention.

### Safety

- Consolidation never modifies 3x-ui counters and avoids duplicate active targets for the same traffic row.
- Incompatible, disabled, unlimited, or mismatched clients are skipped and audited instead of being adopted.

## v0.2.0-beta - Unreleased

### Added

- Persistent `enable-all` scopes that auto-enroll future matching clients.
- `enable-all --once` snapshot mode for current clients only.
- `cleanup` command with dry-run, retention override, and explicit VACUUM support.
- Automatic metadata cleanup for missing clients, disabled rules/scopes, and old audit events.
- v0.2.0-beta release notes.

### Safety

- Client tracking uses traffic id, inbound id, and email identity.
- Missing or mismatched clients are marked before pruning.
- Cleanup prunes only XuiFactor metadata and never modifies 3x-ui counters.

## v0.1.0-beta - Unreleased

### Added

- Single-user factor rules for 3x-ui client traffic.
- Bulk factor rules for enabled, limited, and inbound-scoped clients.
- Pause, resume, and disable lifecycle commands with keep-result behavior.
- Daemon tick mode and one-shot tick execution.
- SQLite metadata tables using `xui_factor_*`.
- JSON config file support.
- Doctor diagnostics for config, database, schema, metadata, backups, rules, and service state.
- SQLite-consistent backup command.

### Safety

- Compare-and-swap traffic updates during ticks.
- Reset-aware baseline handling.
- Conflict detection for duplicate active targets.
- Disable behavior that keeps previously factored results and counts future traffic normally.

### Packaging

- Linux release packages for amd64 and arm64.
- systemd service file for daemon operation.
- Install, update, and uninstall scripts.
- Package verification for archive contents, checksums, manifest, config, service file, and staged installer behavior.

### Documentation

- RayLimit-style README.
- Server operations guide.
- First beta release notes.
