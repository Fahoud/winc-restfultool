# RESTful Tool

[English](README.md) · 简体中文

一个面向 Java Spring 开发者的本地 Winc 插件：扫描当前工作区中的 Spring MVC Controller 接口定义，并通过 Winc 原生的快速打开面板按接口路径快速查找，选中后直接定位到对应的 Java 方法声明行。

第一版仅支持 Windows 和 Java Spring MVC，其他语言与框架后续考虑。

## 功能

- 扫描当前工作区，支持多模块 Maven 项目。
- 收录标准 Spring MVC Controller：类上标注 `@Controller` / `@RestController`（含项目内自定义组合元注解），方法上标注 `@RequestMapping`、`@GetMapping`、`@PostMapping`、`@PutMapping`、`@DeleteMapping`、`@PatchMapping`。
- 合并类级与方法级字面量路径，保留 `{id}` 和正则占位符；常量引用与字符串拼接会保留并标记为「路径未解析」。
- 支持按接口路径进行不区分大小写、忽略分隔符的全子序列模糊匹配，以及空格分隔的多关键字查询。
- 通过 `contributes.pickerProviders` 接入 Winc 原生快速打开面板，支持触发前缀、工具栏按钮、项目右键菜单和快捷键。
- 选中接口后定位到对应 Java 文件的方法声明行。
- 在工作区缓存按文件指纹组织的索引 `.winc/restful-tool/index.json`，增量校验只重新解析新增/变更文件；provider 查询只读缓存，同时按节流间隔在后台校验索引。
- 冷启动（无缓存）在 5 秒预算内同步构建并立即展示结果；更大的工作区自动退回后台构建。

## 运行要求

- Windows（第一版暂不支持 macOS 与 Linux）。
- 需要包含 `contributes.pickerProviders` 扩展点的 Winc `>= 0.4.0`。
- 插件只启动随插件分发的 `bin/windows/restful-tool.exe`，不需要用户机器安装 JDK、Python、PowerShell 等运行时。

## 使用

1. 在 Winc 中打开 Java Spring 项目或目录。
2. 打开 Winc 快速打开面板，输入 `?` 进入「Controller 接口」选取器；也可以使用工具栏按钮「定位 Controller 接口」（仅 Java 文件活动时显示）、项目右键菜单或快捷键 `Ctrl+Alt+/`。
3. 输入路径片段，例如 `users{id`、`uid` 或 `id api`，用 ↑ / ↓ 选择结果后按 Enter。
4. 对应的 Java 文件会在方法声明行打开。
5. Java 或 `pom.xml` 文件变化后，索引会在数秒内于后台自动刷新；需要强制全量重建时，在项目右键菜单或命令面板运行「刷新 Controller 接口索引」。

### 匹配规则

- 仅搜索完整接口路径。
- 匹配不区分大小写，并忽略 `/`、`{`、`}`、`:`、`-`、`_`、`.` 等非字母数字分隔符。
- 支持全长子序列匹配，例如 `uid` 可命中 `/api/users/{id}`。
- 空格分隔多个关键字，各关键字都需独立命中，例如 `id api` 可命中 `/api/users/{id}`。

## 入口

| 入口 | 位置 | 说明 |
| --- | --- | --- |
| 定位 Controller 接口 | 快速打开（`?`）、命令面板、Java 文件工具栏、项目右键菜单、`Ctrl+Alt+/` | 打开可搜索的接口选择列表 |
| 刷新 Controller 接口索引 | 命令面板、项目右键菜单 | 从零全量重建 `.winc/restful-tool/index.json` |

## 权限

清单仅申请 `${plugin:dir}/bin/windows/restful-tool.exe` 的 `process` 权限，首次启用插件时需在 Winc 中批准。

## 开发

- 扫描器源码（位于仓库根目录）：`scanner/main.go`、`scanner/scanner.go`、`scanner/go.mod`。
- 在仓库根目录构建 Windows 可执行文件（Go 1.21+）：

  ```powershell
  cd scanner
  $env:CGO_ENABLED = "0"
  go build -trimpath -ldflags "-s -w" -o ../plugins/restful-tool/bin/windows/restful-tool.exe .
  ```

- 扫描器命令行模式：
  - `restful-tool.exe --mode provider <工作区> [查询]`：输出 `value<TAB>label<TAB>detail` 候选行（只读缓存，索引过期时拉起节流的后台校验）
  - `restful-tool.exe --mode locate <工作区> <相对路径:行号>`：在 Winc 中打开对应接口
  - `restful-tool.exe --mode refresh <工作区>`：从零全量重建缓存索引
  - `restful-tool.exe --mode check <工作区>`：后台进程使用的内部增量校验
- 在 Winc 中打开 **设置 → 插件 → 添加插件 → 加载开发插件**，选择仓库中的 `plugins/restful-tool` 目录。
- 在仓库根目录使用支持 `pickerProviders` 的 Winc 构建运行 `winc plugin check plugins/restful-tool` 校验清单。

## 限制

- 第一版仅支持 Java Spring MVC Controller。
- 映射路径中的常量引用和字符串拼接暂不静态解析；这些条目会标记为未解析，且不参与路径模糊搜索。
- 缓存写入当前工作区的 `.winc/restful-tool/index.json`（另有 `refresh.state`、`refresh.lock` 辅助文件）；如果项目不需要版本控制该目录，请将 `.winc/` 加入项目 `.gitignore`。
- 从 0.2.x 升级后的首次启动会重建一次索引（旧缓存不兼容）。

> AI生成
