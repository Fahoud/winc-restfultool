# Changelog

## 0.3.2 - 2026-12-30

- Replaced the lock-file sentinel with an OS file lock (`LockFileEx` on Windows, `flock` elsewhere): the lock is released by the kernel as soon as the holding process exits or is killed, so a crashed or closed process no longer leaves a stale lock that blocked queries for 60 seconds, and long first-time index builds can no longer be taken over as "stale" by concurrent processes.
- The lock file is never deleted and no longer decides mutual exclusion, removing the stale-takeover race and cross-owner lock deletion; the cache is written and `refresh.state` is updated before the lock is released.
- Queued background `check` runs wait up to 2 s for the lock and skip when another process has already finished a check in the meantime, so repeated provider calls during a long build no longer pile up redundant rebuilds; the state file is marked as checked when a build starts.
- Orphaned `*.tmp` files left by interrupted writes are cleaned up by the next lock holder, and real lock or cache errors are reported as such instead of being disguised as "another build in progress".
- Added unit tests for the queued-check skip rules, start-of-build state marking, and lock error propagation.

## 0.3.1 - 2026-12-29

- Security: removed the `cmd.exe /c start` shell path when opening `winc://` URIs; on Windows the scanner now calls `ShellExecuteW` directly, and `winc://` paths use full percent-encoding, so `&` and other shell metacharacters in workspace paths can no longer inject commands.
- Security: `locate` now rejects absolute paths, drive-qualified paths, non-`.java` targets and `..` traversal, and re-checks symlink/junction resolution so the target file must stay inside the workspace.
- Hardened cache trust: every cached file path and endpoint value is validated on load (relative `.java` path, positive line number, HTTP method whitelist); forged or corrupt caches are discarded and rebuilt, and future `refresh.state` timestamps no longer suppress background checks.
- Added security regression tests for URI escaping, path confinement, forged cache rejection and future-timestamp refresh; rebuilt `bin/windows/restful-tool.exe`.

## 0.3.0 - 2026-12-28

- Rebuilt the index pipeline for large workspaces (measured on a 4,731-file Maven project): full rebuild about 1.0–1.4 s (was 3.3–15.2 s), cold-start picker ready in about 1.2–1.4 s, and cached queries return in well under a second (was up to several seconds, sometimes hitting the 10 s picker timeout).
- The scanner now pre-filters files by raw `@Controller`/`@RestController` (plus project-local composed meta-annotations) so only candidate controllers are fully parsed, runs stages in parallel, and parses each file once (merged comment/literal masking, precompiled regexes, allocation-free prefix scans).
- Cache format v4 stores per-file fingerprints, module names, meta-annotation definitions, and per-file entries, enabling incremental rescans: only new/changed files are re-parsed (unchanged check about 0.4–0.6 s including full directory walk), `pom.xml` edits only remap module names, and meta-annotation definition changes trigger a safe full re-parse.
- Provider queries now read the cache only and never walk the workspace; a detached background `--mode check` process (throttled to once per 2 s, guarded by a lock file) refreshes the index, so typing stays responsive and file edits appear on subsequent queries.
- Cold start (no cache) synchronously builds within a 5 s budget and returns results directly; larger workspaces fall back to the background build and return an empty list for the first query.
- Compact JSON cache (per-entry labels are derived on the fly), atomic cache/state writes, stale-lock recovery, and read-failure protection that keeps the previous cache intact.
- Note: the first start after upgrading rebuilds the index once because cache v3 files are no longer readable.
- Added Go unit tests covering parsing, meta-annotation closure, incremental-vs-full consistency, and search ordering; `discover`/`provider` output is byte-identical to 0.2.0 on the reference workspace.

## 0.2.0 - 2026-12-22

- Switched the plugin from the initial curl scaffold to the `contributes.pickerProviders` quick open extension.
- Added a Go workspace scanner for Java Spring MVC Controller endpoints, including composed Controller meta-annotations, class/method mapping path merging, multi-module Maven module names, unresolved path marking, and method-line values.
- Added a query-mode picker provider with a `?` trigger, toolbar button, project context menu entries, and the `Ctrl+Alt+/` shortcut.
- Added path search with normalized full-subsequence matching and space-separated multi-keyword queries.
- Added endpoint selection that opens the Java method declaration line in Winc.
- Added the workspace cache `.winc/restful-tool/index.json` with automatic fingerprint rescan and a manual refresh command.
- Built and bundled `bin/windows/restful-tool.exe`; updated locales and documentation.

## 0.1.0 - 2026-12-21

- Initial scaffold: v1 manifest, locales, icon, settings, inputs, a curl-based
  request command, a toolbar button and a project context menu entry.

> AI生成
