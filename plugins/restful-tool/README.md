# RESTful Tool

English · [简体中文](README.zh-CN.md)

A local Winc plugin for Java Spring developers: it builds an index of Spring MVC Controller endpoints in the current workspace and lets you locate an endpoint definition from Winc's quick open panel. Selecting an endpoint opens its Java file at the method declaration line.

This first version supports Windows and Java Spring MVC only; other languages and frameworks are planned for later.

## Features

- Scans the current workspace, including multi-module Maven projects. It skips build output and dependency directories (`target`, `build`, `out`, `node_modules`, `.git`, `.winc`), `src/test` subtrees and symbolic links, and caps a scan at 50,000 Java files.
- Indexes standard Spring MVC controllers with `@Controller` / `@RestController` (including project-defined composed meta-annotations) and mapping annotations such as `@RequestMapping`, `@GetMapping`, `@PostMapping`, `@PutMapping`, `@DeleteMapping`, and `@PatchMapping`.
- Merges class-level and method-level literal paths; preserves `{id}` and regex placeholders. Constant references and concatenated expressions are kept and marked as unresolved.
- Searches endpoint paths with case-insensitive, separator-ignoring matching: exact, prefix and contiguous matches rank above full-subsequence matches, and space-separated multi-keyword queries are supported. Results are capped at 5,000 candidates and the list is deterministic for an empty query.
- Uses Winc's native quick open panel through `contributes.pickerProviders`, with a trigger prefix, toolbar button, project context menu, and keyboard shortcut.
- Jumps directly to the Java method declaration line when an endpoint is selected.
- Caches a per-file fingerprint index (cache format v4) at `.winc/restful-tool/index.json` and re-parses only new/changed files on incremental checks; editing `pom.xml` only remaps module names, while changes to custom meta-annotation definitions trigger a safe full re-parse.
- Provider queries read the cache only; a throttled (once per 2 s) detached background check keeps the index fresh. Cold start (no cache) builds the index synchronously within a 5 s budget and shows results immediately; larger workspaces fall back to a background build.
- Hardened against untrusted workspace data: cached file paths and endpoint values are validated on load and invalid caches are discarded and rebuilt; `locate` accepts only `.java` paths inside the workspace (rejecting absolute, drive-qualified and `..` paths and symlink/junction escapes), and opens `winc://` URIs directly via `ShellExecuteW` with full percent-encoding instead of going through a shell.

## Requirements

- Windows (first version; macOS and Linux are not supported yet).
- Winc `>= 0.4.0` with the `contributes.pickerProviders` extension.
- The plugin starts only its bundled executable `bin/windows/restful-tool.exe`. JDK, Python, PowerShell, and other runtimes are not required on the user's machine.

## Usage

1. Open a Java Spring project or folder in Winc.
2. Open Winc's quick open panel and type `?` to enter the Controller Endpoints provider. You can also use the toolbar button **Locate Controller Endpoint** (shown while a Java file is active), the project context menu, or `Ctrl+Alt+/`.
3. Type a path fragment such as `users{id`, `uid`, or `id api`, then select a result with ↑ / ↓ and press Enter.
4. The matching Java file opens at the method declaration line.
5. When Java or `pom.xml` files change, the index refreshes automatically in the background within a few seconds (checks are throttled to once every 2 s); run **Refresh Controller Endpoint Index** from the project context menu or command palette to force a full rebuild (waits up to 5 s if a background check is running).

### Matching rules

- Only the complete endpoint path is searched.
- Matching is case-insensitive and ignores non-alphanumeric separators such as `/`, `{`, `}`, `:`, `-`, `_`, and `.`.
- Matching tiers, in order: exact path, prefix, contiguous substring, then full subsequence; within a tier, tighter matches and shorter paths rank first.
- For example, `uid` matches `/api/users/{id}` as a subsequence.
- Spaces split multiple keywords; every keyword must match independently (for example, `id api` matches `/api/users/{id}`).
- Unresolved entries are excluded when a query is entered, and listed after resolved entries for an empty query.

## Entries

| Entry | Where | Description |
| --- | --- | --- |
| Locate Controller Endpoint | Quick open (`?`), command palette, Java file toolbar, project context menu, `Ctrl+Alt+/` | Opens the searchable endpoint picker |
| Refresh Controller Endpoint Index | Command palette and project context menu | Rebuilds `.winc/restful-tool/index.json` from scratch and reports the result as a notification |

## Permission

The manifest requests only the `process` permission for `${plugin:dir}/bin/windows/restful-tool.exe`. Approve it when enabling the plugin.

## Development

- Scanner source (repository root): `scanner/main.go`, `scanner/scanner.go`, `scanner/open_windows.go`, `scanner/open_other.go`, `scanner/lock.go`, `scanner/detach_*.go`, `scanner/scanner_test.go`, `scanner/go.mod`.
- Build the Windows executable from the repository root (Go 1.21+):

  ```powershell
  cd scanner
  $env:CGO_ENABLED = "0"
  go build -trimpath -ldflags "-s -w" -o ../plugins/restful-tool/bin/windows/restful-tool.exe .
  go test ./...
  ```

- Continuous integration: `.github/workflows/build-windows.yml` runs on pushes to `main` touching `scanner/**` or the workflow file, and on manual dispatch. It runs `go test ./...`, builds the Windows amd64 executable, uploads it as artifact `restful-tool-windows-<run_id>`, and commits the rebuilt binary back to `main` with the source commit, run link and SHA-256 in the commit message (`[skip ci]`).
- Scanner CLI modes:
  - `restful-tool.exe --mode provider <workspace> [query]` — print `value<TAB>label<TAB>detail` candidates (reads the cache; spawns a throttled background check when stale)
  - `restful-tool.exe --mode discover <workspace> [query]` — legacy listing: `<METHOD> <path> · <module> · <controller> · <value>`
  - `restful-tool.exe --mode locate <workspace> <relative-path:line>` — open the endpoint in Winc
  - `restful-tool.exe --mode refresh <workspace>` — rebuild the cached index from scratch
  - `restful-tool.exe --mode check <workspace>` — internal incremental refresh used by the background process
- In Winc, use **Settings → Plugins → Add Plugin → Load Development Plugin** and choose the `plugins/restful-tool` folder in the repository.
- Validate from the repository root with a Winc build that supports `pickerProviders`: `winc plugin check plugins/restful-tool`

## Limitations

- Only Java Spring MVC controllers are supported in this version.
- Constant references and string concatenation in mapping paths are not resolved; such entries are displayed as unresolved and are excluded from path search.
- The cache is written inside the workspace at `.winc/restful-tool/index.json` (plus `refresh.state` / `refresh.lock` bookkeeping files); add `.winc/` to the project's `.gitignore` if it should not appear in version control. The cache is treated as untrusted input: if it is corrupt or contains invalid entries it is discarded and rebuilt.
- After upgrading from 0.2.x (or older), the first start rebuilds the index once because cache format v4 is not backward compatible.

> AI生成