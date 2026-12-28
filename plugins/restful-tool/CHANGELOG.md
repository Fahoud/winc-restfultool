# Changelog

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
