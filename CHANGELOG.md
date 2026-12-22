# Changelog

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