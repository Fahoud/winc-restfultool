# RESTful Tool

English · [简体中文](README.zh-CN.md)

A local Winc plugin for Java Spring developers: it builds an index of Spring MVC Controller endpoints in the current workspace and lets you locate an endpoint definition from Winc's quick open panel. Selecting an endpoint opens its Java file at the method declaration line.

This first version supports Windows and Java Spring MVC only; other languages and frameworks are planned for later.

## Features

- Scans the current workspace, including multi-module Maven projects.
- Indexes standard Spring MVC controllers with `@Controller` / `@RestController` (including project-defined composed meta-annotations) and mapping annotations such as `@RequestMapping`, `@GetMapping`, `@PostMapping`, `@PutMapping`, `@DeleteMapping`, and `@PatchMapping`.
- Merges class-level and method-level literal paths; preserves `{id}` and regex placeholders. Constant references and concatenated expressions are kept and marked as unresolved.
- Searches endpoint paths with case-insensitive, separator-ignoring full-subsequence matching and space-separated multi-keyword queries.
- Uses Winc's native quick open panel through `contributes.pickerProviders`, with a trigger prefix, toolbar button, project context menu, and keyboard shortcut.
- Jumps directly to the Java method declaration line when an endpoint is selected.
- Caches the endpoint index at `.winc/restful-tool/index.json`, rescans automatically when Java or `pom.xml` files change, and provides a manual refresh command.

## Requirements

- Windows (first version; macOS and Linux are not supported yet).
- A Winc build with the `contributes.pickerProviders` extension. This repository's development version is `>= 0.3.1030`.
- The plugin starts only its bundled executable `bin/windows/restful-tool.exe`. JDK, Python, PowerShell, and other runtimes are not required on the user's machine.

## Usage

1. Open a Java Spring project or folder in Winc.
2. Open Winc's quick open panel and type `?` to enter the Controller Endpoints provider. You can also use the toolbar button **Locate Controller Endpoint** (shown while a Java file is active), the project context menu, or `Ctrl+Alt+/`.
3. Type a path fragment such as `users{id`, `uid`, or `id api`, then select a result with ↑ / ↓ and press Enter.
4. The matching Java file opens at the method declaration line.
5. Run **Refresh Controller Endpoint Index** from the project context menu or command palette to rebuild the cache manually.

### Matching rules

- Only the complete endpoint path is searched.
- Matching is case-insensitive and ignores non-alphanumeric separators such as `/`, `{`, `}`, `:`, `-`, `_`, and `.`.
- Characters may match as a full subsequence: for example, `uid` matches `/api/users/{id}`.
- Spaces split multiple keywords; every keyword must match independently (for example, `id api` matches `/api/users/{id}`).

## Entries

| Entry | Where | Description |
| --- | --- | --- |
| Locate Controller Endpoint | Quick open (`?`), command palette, Java file toolbar, project context menu, `Ctrl+Alt+/` | Opens the searchable endpoint picker |
| Refresh Controller Endpoint Index | Command palette and project context menu | Rebuilds `.winc/restful-tool/index.json` |

## Permission

The manifest requests only the `process` permission for `${plugin:dir}/bin/windows/restful-tool.exe`. Approve it when enabling the plugin.

## Development

- Scanner source: `scanner/main.go`, `scanner/scanner.go`, `scanner/go.mod`.
- Build the Windows executable (Go 1.21+):

  ```powershell
  cd scanner
  $env:CGO_ENABLED = "0"
  go build -trimpath -ldflags "-s -w" -o ../bin/windows/restful-tool.exe .
  ```

- Scanner CLI modes:
  - `restful-tool.exe --mode provider <workspace> [query]` — print `value<TAB>label<TAB>detail` candidates
  - `restful-tool.exe --mode locate <workspace> <relative-path:line>` — open the endpoint in Winc
  - `restful-tool.exe --mode refresh <workspace>` — rebuild the cached index
- In Winc, use **Settings → Plugins → Add Plugin → Load Development Plugin** and choose this folder.
- Validate with a Winc build that supports `pickerProviders`: `winc plugin check .`

## Limitations

- Only Java Spring MVC controllers are supported in this version.
- Constant references and string concatenation in mapping paths are not resolved; such entries are displayed as unresolved and are excluded from path search.
- The cache is written inside the workspace at `.winc/restful-tool/index.json`; add `.winc/` to the project's `.gitignore` if it should not appear in version control.

Before publishing to Winc Registry, replace the placeholder id `local.restful-tool` with your own namespace and update `LICENSE` with your author information.

> AI生成