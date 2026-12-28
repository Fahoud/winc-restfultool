# winc-restfultool

RESTful Tool is a local Winc plugin for Java Spring developers: it indexes Spring MVC Controller endpoints in the current workspace (including multi-module Maven projects) and opens the selected endpoint's Java method declaration line from Winc's quick open panel. This first version supports Windows and Java Spring MVC only.

The plugin lives in [`plugins/restful-tool`](plugins/restful-tool), following the Winc Registry repository layout. See its [English README](plugins/restful-tool/README.md) or [简体中文 README](plugins/restful-tool/README.zh-CN.md) for features, requirements, usage and matching rules.

## Repository layout

- `plugins/restful-tool/` — the Winc plugin: `plugin.json`, locales, icon, prebuilt scanner executable, documentation, changelog and license.
- `scanner/` — Go source of the bundled scanner executable.

## Install

- From this repository: in Winc, open **Settings → Plugins → Add Plugin → Install from Git URL** and enter `https://github.com/Fahoud/winc-restfultool.git`. Winc discovers the plugin under `plugins/restful-tool`.
- From a ZIP archive: in Winc, open **Settings → Plugins → Add Plugin → Choose ZIP archive** and select the archive packed with `winc plugin pack plugins/restful-tool`.

## Build

Build the bundled Windows executable (Go 1.21+) from the repository root:

```powershell
cd scanner
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags "-s -w" -o ../plugins/restful-tool/bin/windows/restful-tool.exe .
```

Check the plugin with a Winc build that supports `contributes.pickerProviders`:

```powershell
winc plugin check plugins/restful-tool
```

## License

MIT — see [`plugins/restful-tool/LICENSE`](plugins/restful-tool/LICENSE).
