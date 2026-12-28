# RESTful Tool 索引性能优化设计方案

> 日期：2026-12-28
> 范围：Winc 插件 `plugins/restful-tool`（Go 扫描器 `scanner/`）的 API 索引构建、缓存与查询路径
> 状态：待审核

## 1. 背景与实测

在 `D:\tisson\bs_clone\bs-java`（多模块 Maven，4731 个 `.java`，2027 个接口，缓存版本 3 下 `index.json` 约 1.8 MB）上实测：

| 场景 | 现状耗时 | 说明 |
| --- | --- | --- |
| 冷启动全量扫描 | **15.2 s**（超 10 s 超时） | `PROVIDER_TIMEOUT = 10s`，首次打开选取器会超时无结果 |
| 热盘后全量扫描 | 3.7 s | `collectSourceFiles` 0.46 s + `buildControllerAnnotationSet` 0.97 s + 主循环约 2.3 s |
| 每次 provider 查询（缓存命中） | 约 1.8–2.6 s（含进程启动） | 其中同步遍历目录校验指纹约 0.45 s，读 1.8 MB JSON 约 10 ms |
| 改动任意 Java 文件后 | 触发一次全量重扫（3.7–15 s） | 缓存只有全局指纹，无按文件粒度 |

根因：

1. **冷扫描超时**：`buildControllerAnnotationSet` 把全部 `.java` 完整读一遍找 `@interface`，主循环又读一遍；4731 个文件中真正的 Controller 只有约 320 个，其余九成文件仍完整执行去注释、字面量打码、花括号深度表、class 正则；全程单线程；存在 `prefixStart` 每次 class 匹配分配 `O(n)` 切片、循环内 `regexp.MustCompile`、`computeDepths` 重复计算等热点。
2. **每次查询都在同步扫描**：`provider` 每次调用都 `WalkDir` 全目录并 `d.Info()` 校验全部文件指纹，只要有任何文件变动就同步全量重扫。Winc 的 query 模式每次输入变化都会调用一次 provider 命令，因此输入按键也在等待扫描。
3. **缓存粒度过粗**：`index.json` 只有全局文件列表 + 接口列表，改一个文件只能全量重建；带有可推导字段 `label`，缩进 JSON 体积 1.8 MB。

## 2. 目标与约束

- 不改变：匹配规则（不区分大小写、忽略分隔符、全子序列、空格多关键字及排序）、入口、picker `query` 模式、输出格式 `value<TAB>label<TAB>detail`、缓存路径 `.winc/restful-tool/index.json`。
- 任何 provider 查询都不能逼近 Winc 的 10 s 超时：查询路径只读缓存，不做工作区扫描。
- 冷启动（无缓存）在 5 s 预算内同步构建并直接返回结果；超预算转后台构建。
- 结果与旧版等价：同一工作区、同一状态下 `discover` / `provider` 输出逐字节一致（排序一致）。
- 兼容现有权限与清单：不新增权限；后台任务仍由同一个 `restful-tool.exe` 启动。
- Windows 优先；Go 代码保持可跨平台编译（进程分离用 build tag 实现）。

## 3. 总体架构

三层叠加：

1. **扫描引擎瘦身**：单遍读取 + 预筛（只完整解析疑似 Controller 的文件）+ 并发 worker 池 + 热点清理 + 紧凑缓存。
2. **按文件增量索引（缓存版本 4）**：按文件存指纹、模块名、解析产物；重扫时只解析新增/变更文件。
3. **查询路径只读缓存 + 后台增量校验**：provider 立即返回缓存结果；按节流间隔异步启动 `--mode check` 子进程做增量校验与重建，带锁互斥。

流程：

```
provider（每次输入）
  ├─ 读 index.json → 内存过滤排序 → 输出（毫秒级）
  └─ 距上次校验 >= 2s → 分离进程启动 --mode check
                              ├─ 加锁 refresh.lock
                              ├─ 遍历目录比对 size/mtime
                              ├─ 并行解析新增/变更文件（必要时全量重解析）
                              ├─ 原子写回 index.json
                              └─ 更新 refresh.state，释放锁
```

## 4. 第一层：扫描引擎瘦身

### 4.1 预筛：只完整解析疑似 Controller 的文件

新增两阶段处理（针对"待解析文件"，全量扫描时即全部 `.java`，增量时即变更文件）：

1. **元注解阶段**：并发读取文件原始字节，只检查 `bytes.Contains(data, "@interface")`；命中的少数文件解析 `@interface` 定义，产出 `metaDefs: map[注解名][]父注解名`。合并缓存中未变更文件的 `metaDefs`，推导 Controller 注解集合（默认 `Controller`、`RestController`，按现有不动点闭包加入项目内自定义组合元注解）。
   - 增量场景下若本次没有 `@interface` 文件新增/变更/删除，直接复用缓存中的 `controllerAnnotations`，跳过本阶段。
2. **解析阶段**：对每个待解析文件，若原始字节中存在任一 Controller 注解（`bytes.Contains(data, "@"+name)`），才进入完整解析；否则直接产出空记录（无 entries）。
   - 预筛基于原始字节包含判断，真实注解必然命中；注释/字符串中的出现只会多解析、不会漏。
   - 只有 Controller 类可能产出接口，因此预筛不改变结果。

读取策略：元注解阶段并发读取时把文件字节保留在内存（总保留上限 128 MB，单文件上限 2 MB，超出部分在解析阶段回读），避免两次全量读盘；未命中 `@interface` 且不含任何待检查注解的文件无需再读。

### 4.2 并发流水线

- 固定 worker 池：`runtime.GOMAXPROCS(0)`，上限 16，至少 1。
- 每个文件按索引写入结果切片，归并后按 path 排序，保证输出确定性（与单线程结果一致）。
- 增量扫描时通常只有 1 个变更文件，直接单线程处理，不额外起 worker。

### 4.3 解析热点清理

- `prefixStart`：移除每次调用分配的 `parenAt := make([]int, idx)`（O(n) 内存/时间复杂度），改为从 `idx-1` 反向扫描并维护未配对 `)` 计数：`parenDepth(i) == 0` 等价于反向扫描时未配对右括号计数为 0；边界判断（`;` 且 `depths[i]==0`，或 `}` 且 `depths[i+1]==0`）保持不变。
- 正则：`abstract` 判断的 `regexp.MustCompile` 从循环内提到包级变量；`classRe`、`@interface` 正则包级预编译复用。
- `computeDepths`：每个文件只计算一次，作为参数传入 `parseControllerMethods`，删除函数内重复计算。
- 合并 `stripJavaComments` 与 `maskJavaLiterals` 为单遍扫描 `scanJavaSource(src) (code, mask string)`：一次遍历同时产出"注释替换为空格的 code"和"字面量也替换为空格的 mask"，保持换行符以保留行号，语义与原两步一致。
- 每文件只处理一次：读取 → 单遍 scanJavaSource → `lineStartsOf` → `computeDepths` → class 正则 →（命中时）方法解析。

### 4.4 缓存瘦身

- JSON 使用紧凑格式（`json.Marshal`，无缩进）。
- `Entry` 不再序列化 `label`（可由 `method/path/module/controller/value` 推导）：`provider` 本来就动态拼 label；`discover` 改用同一拼接函数，输出格式与旧版逐字节一致：
  - 正常：`<METHOD> <path> · <module> · <Controller#method> · <value>`
  - 未解析：`[路径未解析] <METHOD> <raw> · <module> · <Controller#method> · <value>`
- 预计 `index.json` 体积从约 1.8 MB 降到约 400–500 KB，反序列化约 5–10 ms。

## 5. 第二层：按文件增量索引（缓存版本 4）

### 5.1 文件结构

`version: 4`（旧版本缓存直接忽略并重建）：

```json
{
  "version": 4,
  "generatedAt": "2026-12-28T10:00:00+08:00",
  "stats": {
    "javaFiles": 4731,
    "endpoints": 2027,
    "unresolved": 0,
    "durationMs": 820,
    "truncated": false,
    "changedFiles": 1,
    "parsedFiles": 1,
    "full": false
  },
  "controllerAnnotations": ["Controller", "RestController", "MyController"],
  "poms": [
    { "path": "bs-user/pom.xml", "size": 2048, "mtime": 1766000000000000000, "artifactId": "bs-user" }
  ],
  "files": [
    {
      "path": "bs-user/src/main/java/com/x/FooController.java",
      "size": 2048,
      "mtime": 1766000000000000000,
      "module": "bs-user",
      "metaDefs": { "MyController": ["RestController", "RequestMapping"] },
      "entries": [
        {
          "value": "bs-user/src/main/java/com/x/FooController.java:42",
          "method": "GET",
          "path": "/api/users/{id}",
          "module": "bs-user",
          "controller": "FooController#get",
          "unresolved": false
        }
      ]
    }
  ]
}
```

说明：

- `files[]` 覆盖扫描范围内的全部 `.java` 文件（无接口的文件 `entries` 为空/省略），是增量比对与复用的基础。
- `metaDefs` 仅 `@interface` 定义文件有值；`controllerAnnotations` 是推导后的生效集合。
- `poms[]` 缓存 `pom.xml` 指纹与解析出的 `artifactId`，用于模块名重算。
- `stats` 在旧字段基础上追加 `changedFiles`（本次变化文件数）、`parsedFiles`（本次完整解析文件数）、`full`（是否全量重建）。
- 旧版 `Label` 字段不再写入；`Entry` 的 JSON 字段为 `value/method/path/module/controller/unresolved`。

### 5.2 增量重扫流程

输入：工作区根目录、已有缓存（可无）、模式（check / refresh / 冷启动同步 / 首次构建）。

1. **收集清单**：沿用 `collectSourceFiles` 的排除规则（`target`、`build`、`out`、`node_modules`、`.git`、`.winc`、符号链接、`src/test`）、`maxScanFiles=50000` 上限、排序与 `truncated` 语义。返回全部 java 与 pom 的 `path/size/mtime`。
   - 优化点：只对 `.java` / `pom.xml` 条目计算相对路径，目录项与无关文件不做 `filepath.Rel`。
   - 若 `truncated` 与缓存记录的 `truncated` 不一致，按全量重建处理。
2. **差量对比**：
   - 新增文件 → 解析；`size` 或 `mtime` 变化 → 重新解析；
   - 删除文件 → 丢弃记录；
   - 未变化 → 复用记录（不读盘、不解析）。
   - 仅 `pom.xml` 指纹变化时：重解析变化的 pom 的 `artifactId`，并对全部 java 记录重算 `module`（更新 entry 的 `module`，不重新解析 Java 源码）。pom 新增/删除同样触发模块重算。
3. **元注解集合**：合并全部记录（复用 + 本次解析）的 `metaDefs` 重算生效集合；若与缓存中的 `controllerAnnotations` 不同，则把所有文件标记为待解析，按新集合做一次全量重解析（仅在自定义元注解定义变更时发生）。
4. **解析**：按第一层引擎处理待解析文件；未变更文件直接复用。
5. **组装**：扁平化出全部 entries，按现有排序规则（未解析在后、模块、路径、方法序号、值）供查询使用；写入缓存用紧凑 JSON、临时文件 + 原子重命名。扫描失败或中止时保留旧缓存。

### 5.3 增量与全量的一致性

- 复用记录的 `entries` 与重新解析同一文件得到的结果完全相同（解析输入仅该文件字节 + 模块名 + 全局元注解集合，后两者变化会分别触发模块重算 / 全量重解析）。
- `truncated` 为 true 时（超 5 万文件）沿用旧行为：只保留扫描到的文件，并在刷新通知中提示。

## 6. 第三层：查询路径改造

### 6.1 provider（query 模式，每次输入调用）

1. 读取 `index.json`（缓存不存在/版本不符/解析失败按无缓存处理）。
2. 无缓存时走"冷启动"（见 6.4）。
3. 有缓存时：扁平化 entries → 现有 `queryTerms`/`score`/`filterEntries` 过滤排序 → 输出。全程不遍历工作区、不写缓存。
4. 同时判断后台校验：读取 `refresh.state`，若不存在或 `now - lastCheckedAt >= 2000ms` 则尝试启动后台检查（见 6.2），主进程不等待。

### 6.2 后台校验进程与文件协议

目录 `.winc/restful-tool/` 下：

- `refresh.lock`：互斥锁。`O_CREATE|O_EXCL` 创建并写入 PID 与启动时间；创建失败时读取锁文件 mtime，超过 60 s 视为陈旧，删除后重试一次；仍失败则说明已有校验在跑，直接跳过。持有者结束（含异常）用 `defer` 删除。
- `refresh.state`：JSON `{ "lastCheckedAt": "RFC3339", "lastCheckedUnixNano": 0, "lastDurationMs": 0, "lastError": "" }`。
  - 后台 check 结束后（成功或失败）更新：成功清空 `lastError`，失败写入错误信息；无论成败都更新 `lastCheckedAt`，避免失败时每次输入都重新拉起。
  - provider 只读该文件（很小），用于节流。
- 后台进程启动方式：`restful-tool.exe --mode check <root>`，不继承标准输入输出（重定向到 null），Windows 下 `SysProcAttr` 设置 `CREATE_NO_WINDOW | DETACHED_PROCESS`（build tag 分平台实现），主进程启动后立即输出并退出。
- `--mode check` 行为：尝试加锁 → 增量重扫（第 5 节流程）→ 原子写回缓存 → 更新 state → 释放锁；成功 `exit 0`，失败 `exit 1`（stderr 不展示，只写入 `lastError`）。

节流语义：2 s 只是启动后台校验的最小间隔；每次 check 完成后下一次输入即可触发新一轮，保证文件改动在数秒内反映到下一次查询。后台校验只遍历目录 + 解析变化文件（bs-java 无变更时约 0.4–0.5 s）。

### 6.3 手动刷新命令（保留）

`--mode refresh <root>`：同步全量重建。

- 尝试获取 `refresh.lock`（若被占用，轮询等待最多 5 s，仍拿不到则报错退出并提示后台校验进行中）。
- 全量重建缓存（忽略旧缓存记录，但复用 `poms` 解析逻辑）→ 写入缓存 → 更新 `refresh.state` → 释放锁。
- 输出格式保持兼容并补充统计：`刷新完成：N 个接口，耗时 X ms，扫描 Y 个文件（重解析 Z 个），缓存 .winc/restful-tool/index.json`。

### 6.4 冷启动（无缓存）

- provider 在 **5 s 预算**内同步执行一次完整构建（使用第一层并行引擎，`deadline = now + 5s`，各阶段与 worker 在检查点响应取消）：
  - 预算内完成：写缓存、更新 `refresh.state`，直接按查询输出结果；
  - 超预算或失败：停止本次构建（不写半成品缓存），尝试启动后台 `--mode check` 做完整构建，本次 provider 输出空列表（stderr 可输出诊断）；用户下一次输入或重开面板即可读到构建完成的缓存。
- 并发防护：同步冷启动同样先获取 `refresh.lock`；拿不到锁说明另一个进程正在构建，直接走"空列表 + 让后台继续"，不重复构建。
- 按第一层优化后 bs-java 冷构建预计 1–2 s，5 s 预算内可一次完成；超大仓库由后台兜底，任何一次调用都不超过约 5 s + 进程启动时间。

### 6.5 查询热路径清单

- 读 1 个紧凑 JSON（约 400–500 KB）；
- 反序列化（约 5–10 ms）；
- 过滤 2027 条 entries（现有评分算法，约 1–2 ms）；
- 输出前 5000 条候选（与现状一致）；
- 读 `refresh.state`（<100 B），必要时脱离一个后台进程（不等待）。

## 7. 错误处理与边界

- 缓存读取失败/损坏/版本不符：按无缓存处理（冷启动流程，重建成功会覆盖损坏文件）。
- 缓存写入：沿用临时文件 + `os.Rename` 原子替换；失败保留旧缓存并向 stderr 报错（provider 仍返回本次结果）。
- 后台 check 失败：保留旧缓存，`refresh.state.lastError` 记录原因；下次节流后可再试。
- 锁残留：60 s 陈旧判定兜底；正常路径 `defer` 释放。
- 扫描范围上限与排除规则不变；`truncated=true` 时保持旧行为。
- 同名同大小但 mtime 未变的修改（极端时间戳精度场景）仍按未变更处理，与现有指纹机制一致。
- 未改变权限声明与命令入口；`--mode check` 仅内部使用，不写入 `plugin.json`。
- 后台进程在 Winc 关闭项目后可能补完当前一次校验（开销约 0.5 s），无副作用。

## 8. 验证计划

### 8.1 等价性（必须）

- 备份旧 exe；在同一 bs-java 工作区分别用旧/新 exe 执行 `--mode discover` 与 `--mode provider`（查询：空、`user`、`id api`、`users{id`、`zzzz`），逐行 diff，要求完全一致（含顺序与 label/detail）。
- 接口数应为 2027、未解析 0，与旧版一致。

### 8.2 增量正确性用例（自动化单测或脚本）

在临时测试工作区构造：

1. 新增 Controller 文件 → 仅该文件被解析，结果与全量重建一致；
2. 删除 Controller 文件 → 记录移除、接口消失；
3. 修改方法路径注解 → 仅该文件重解析；
4. 修改无关 Java 文件内容（不涉及注解）→ 该文件重解析但接口集合不变；
5. 修改 `pom.xml` 的 `artifactId` → 模块名更新、不重新解析 Java；
6. 修改自定义 `@interface` 元注解定义 → 触发全量重解析并更新 Controller 判定；
7. 文件重命名、`src/test` 目录文件、注释/字符串中出现 `@RestController` 的文件；
8. 缓存版本 3 的旧文件存在时自动重建。

对以上每一步断言：增量结果 == 清空缓存后的全量重建结果。

### 8.3 性能基准（bs-java 与插件自身仓库）

记录以下场景的耗时（新旧对比写入交付说明）：

- 冷启动全量构建（无缓存、首次读盘）；
- 热盘全量重建（`--mode refresh`）；
- 无变更的增量校验（`--mode check`）；
- 修改 1 个 Java 文件后的增量校验；
- 缓存命中的 provider 查询（空查询与普通查询）。

### 8.4 其他检查

- `go vet ./...`、`go test ./...`（新增 `scanner/*_test.go`：解析 fixture、预筛/元注解闭包、增量 vs 全量一致性、搜索排序回归）；
- `go build -trimpath -ldflags "-s -w"` 产出 amd64 Windows exe 替换 `plugins/restful-tool/bin/windows/restful-tool.exe`；
- 用支持 `contributes.pickerProviders` 的 Winc 构建执行 `winc plugin check plugins/restful-tool`，要求 0 错误 0 警告；
- 实际 Winc 中打开 bs-java 验证选取器冷启动可用、无超时、输入流畅。

## 9. 改动文件清单

| 文件 | 改动 |
| --- | --- |
| `scanner/scanner.go` | 并发扫描引擎、预筛、元注解阶段、解析热点清理、单遍 code/mask、文件级记录与模块重算、增量合并 |
| `scanner/main.go` | 缓存 v4 读写、provider 只读 + 后台触发 + 冷启动预算、`--mode check`、refresh 与锁/state、Entry label 推导 |
| `scanner/lock.go`、`scanner/detach_windows.go`、`scanner/detach_other.go`（新增） | 锁文件与 state 读写、分离进程启动（build tag） |
| `scanner/*_test.go`（新增） | 解析器回归、元注解闭包、增量一致性、搜索排序 |
| `plugins/restful-tool/bin/windows/restful-tool.exe` | 重新构建 |
| `plugins/restful-tool/README.md`、`README.zh-CN.md` | 更新索引/刷新/冷启动行为说明 |
| `plugins/restful-tool/CHANGELOG.md`、`plugin.json` | 版本 0.3.0 与变更记录 |

## 10. 已确认的决策

| # | 决策点 | 结论 |
| --- | --- | --- |
| 1 | 优化范围 | 三层全做：扫描引擎瘦身 + 按文件增量索引 + 查询只读缓存/后台校验 |
| 2 | 冷启动策略 | 5 s 预算内同步构建并直接出结果，超预算转后台构建并返回空 |
| 3 | picker 模式 | 保持 `query` 模式与现有匹配规则、交互、入口不变 |
| 4 | 后台校验节流 | 默认 2 s；锁文件互斥（60 s 陈旧兜底）；后台失败保留旧缓存 |
| 5 | 版本与文档 | 插件版本升至 0.3.0，更新中英文 README 与 CHANGELOG；先落本设计文档审核后再实现 |

> AI生成
