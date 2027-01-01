# What Your PL Needs

**通用编程语言工程完备性 100 题渐进验证体系**  
*A 100-Challenge Progressive Black-Box Validation Suite & Development Roadmap for General-Purpose Programming Languages*

---

## 为什么做这个项目？ / Why This Exists

当你设计并实现一门新的通用编程语言（PL）时，往往会掉入两个极端：
- 写了几千个孤立算法题或小型语法单测，以为语言已经成熟，结果一写到真实网络代理、崩溃安全存储或大型多模块项目时才发现字符串编码、缓冲流、错误处理、图结构或并发取消处处掣肘；
- 或者过早陷入“只写自举编译器”的单一路径，对二进制位流、部分读/半关闭、流式背压、UTF-8/Unicode 与崩溃恢复长期失明。

**What Your PL Needs** 提供一条从 `#01` 到 `#100` 严格渐进的**真实可用软件与可复用标准库组件**路线图：
1. **为你自己导航，不做“防作弊警察”**：本工具与评测器面向 PL 作者本人的自测与迭代导航。**不设任何反作弊监控**（不剥离 `PATH`、不扫描二进制导入表、不做黑名单审查、不划分信任等级）。`L0–L6` 宿主原语边界与“核心逻辑自研”作为清晰的**君子协定（Honor System）**写在规格中——因为绕过它只会掩盖你自己语言的真实短板。
2. **标准库随进度自然长出**：挑战 `#N` 允许并鼓励直接复用你在 `#01..#(N-1)` 阶段亲手写出的模块，让一门新语言从零标准库一步步成长为工程完备的生态。
3. **黑盒验收 + 范式无关**：只验证外部可观测行为（CLI/字节流/文件/线协议/PTY/C ABI），不绑定变量、OOP、泛型、指针、GC 或特定并发模型，纯函数式、系统级、动态脚本、Actor 与栈/数组语言一律公平。
4. **自带范式无关伪代码与净室参考实现**：每道算法/状态机挑战均在 `SPEC.md` 中给出清晰的范式无关伪代码，并配套净室 Go 参考实现（`reference/go/`，Stage 9 底层 FFI/IPC 辅以 C 夹具），让作者把精力聚焦在语言本身的设计与验证，而非反复啃冷门 RFC 细枝末节。

---

## 核心双指标与两道通过门禁 / Core Metrics & 2-Gate Verdict

| 指标 | 定义 | 工程含义 |
| :--- | :--- | :--- |
| **`Passed`**（`0–100`） | 已通过自动化黑盒验收的挑战总数 | 反映语言的**横向能力覆盖面**（允许先攻克优势领域） |
| **`Progress`**（`0–100`） | 从 `#01` 起**无间断连续通过**的最大题号 | 反映语言的**纵向工程成熟度与标准库基座完整度** |

每道挑战的判定采用简洁透明的**两道硬门禁（2-Gate Pass/Fail）**：
1. **Gate 1 — 功能、规范与对抗正确性（Correctness）**：`smoke` + `conformance` + `adversarial` 全部黑盒用例 100% 通过。
2. **Gate 2 — 刻意设计压力（Design Pressure）**：`stress` 用例满足基线归一化峰值内存上限（`PeakRSS <= M_base + M_working`）、防 $O(n^2)$ 渐近扩展比门禁（`N` vs `10N`）、FD/句柄/崩溃清理与硬超时要求。

> 单题运行耗时与峰值工作内存会完整写入 `report.json`，**仅供语言作者自行观测性能趋势与优化参考**，不作为“跑分淘汰线”。

---

## 仓库结构 / Repository Layout

```text
what-your-pl-needs/
├── README.md                     # 项目总览与快速上手（本文档）
├── LICENSE                       # Apache License 2.0
├── docs/
│   ├── ARCHITECTURE.md           # 架构宪法：L0–L6 君子边界、15 类设计压力、6 类黑盒协议与 wypn 契约
│   └── CATALOG.md                # 经两轮审查验证的完整 #01–#100 选型目录、10 阶段里程碑与复用 DAG
├── runner/                       # 零外部依赖的 Go 黑盒评测引擎 `wypn`（Windows / Linux / macOS 通用）
│   ├── go.mod
│   ├── cmd/wypn/                 # CLI 入口（list / run / test / version）
│   └── internal/                 # config / harness / oracle / report / suites
├── challenges/                   # 逐题精确规格书 SPEC.md（含 CLI 契约、伪代码、Gate 1/2 测试矩阵与复用声明）
│   ├── 01-mininl/SPEC.md         # Stages 1–10 (#01–#100) 全部就绪
│   ├── ...
│   └── 100-plforge/SPEC.md
└── reference/
    └── go/                       # 净室 Go 参考实现（覆盖 #01–#100：pkg/ + cmd/01..100 + #89–#90 C 夹具，附 wypn.toml）
```

---

## 快速开始 / Quickstart

### 1. 克隆并构建零依赖评测器 `wypn`

要求 Go 1.24+（仅使用 Go 标准库，可 100% 离线构建）：

```bash
git clone https://github.com/JDK8u341/what-your-pl-needs.git
cd what-your-pl-needs/runner
go build -o ../wypn ./cmd/wypn
cd ..
```

*(下文从仓库根目录运行。Windows PowerShell 构建时可指定 `-o ..\wypn.exe`，然后用 `.\wypn.exe` 代替 `./wypn`。)*

### 2. 查看已注册挑战列表

```bash
./wypn list
```

### 3. 在净室 Go 参考实现上运行全部 100 题（`#01–#100`）

完整验收需要启用 cgo、可用的 C 工具链（供原生夹具与 #90 FFI 使用），并允许本地子进程、回环网络和文件系统操作。 #100 浸泡测试必须能实时采样被测进程的 RSS 与描述符/句柄；目前 Linux、Windows 有对应采样实现，macOS 可以构建 runner，但 #100 在缺测量时不能宣称完整通过。`Passed`、`Progress` 以本次报告为准；`--skip-stress` 只运行 Gate 1，不计入完整通过数。

```bash
./wypn run --config reference/go/wypn.toml --only 1-100 --report report.json
```

常用调试选项：
- 仅跑单题或子集：`./wypn test 1,17,30,45,68,93,100 --config reference/go/wypn.toml` 或 `./wypn test 91-100 --config reference/go/wypn.toml`
- 跳过压力测试（开发期快速跑功能回归）：`./wypn run --config reference/go/wypn.toml --only 1-100 --skip-stress`
- 失败自动复现包：任意用例失败时，`wypn` 自动在 `.wypn-repro/<id>-<case>/` 下保存可重放复现包，包含 `meta.json`（完整命令参数、退出码、资源指标、往返 `act.Invoke` 子调用轨迹及大流/大夹具截断说明）、`stdin.bin`（超 1 MiB 流式 `StdinGen` 输入保存前 64 KiB `stdin_sample.bin` + 总字节数与 SHA-256）、`sandbox/`（`fs-sandbox` 初始输入夹具快照）、`subcall_<k>_{stdin,stdout,stderr}`（二次调用失败日志）、`expected.txt`、`actual.txt` 与 `stderr.txt`。

---

## 接入你自己的编程语言 / Plug In Your Own PL

在你的语言项目根目录放置一份极简的 `wypn.toml`：

```toml
[language]
name = "MyLang"
version = "0.2.0"
paradigm = "pure-functional"   # 仅作画像记录，不影响判定
host_runtime = "native"        # native | vm | interpreter | wasi | platform-host

[lifecycle]
# 可选：构建阶段独立于单测超时；支持 {id}("01")、{slug}("mininl")、{build_dir}、{workdir}、{exe}
build_cmd = ["mylang", "build", "--release", "challenges/{id}-{slug}", "-o", "{build_dir}/{id}-{slug}{exe}"]
# 必填：黑盒执行命令；wypn 会在其后追加各挑战 SPEC.md 规定的 argv
run_cmd = ["{build_dir}/{id}-{slug}{exe}"]
# 可选：构建产物目录（默认 ".wypn-build"）
build_dir = ".wypn-build"
# 可选：用于测量基线内存 M_base 与冷启动时间 T_boot 的校准命令（默认以空 stdin 运行 #01）
# calibrate_cmd = ["{build_dir}/01-mininl{exe}"]
# 可选：命令执行工作目录（默认配置文件所在目录）
# workdir = "."
```

对于解释型 / VM 语言，可省略 `build_cmd`，直接配置 `run_cmd`（**务必为入口脚本添加 `{workdir}` 前缀**）：

```toml
[lifecycle]
run_cmd = ["myvm", "{workdir}/challenges/{id}-{slug}/main.my"]
```

> **为什么解释器入口脚本要写 `{workdir}` 前缀？**  
> 在 `fs-sandbox` 文件类挑战（如 `#04`、`#25` 等）中，`wypn` 会将子进程的当前工作目录（`cwd`）切换到每个用例独立的临时沙箱目录，使挑战传入的相对文件名（如 `bin.dat`、`input.tar`）自动指向沙箱内夹具；同时 `wypn` 只会对可执行文件本身（`run_cmd[0]`）解析相对路径。给脚本路径加上 `{workdir}` 即可将其锚定在你的项目根目录，而不会影响沙箱内的挑战文件参数。

然后按顺序从 `#01` 推进，随时查看你的 `Passed`、`Progress` 与 15 类设计压力健康度：

```bash
./wypn run --config path/to/your-pl/wypn.toml --only 1-100 --report mylang-report.json
```

---

## 十阶段演进路线与当前实现状态 / 10-Stage Roadmap

| 阶段 | 题号 | 主题 | 宿主原语层 | `Progress` 里程碑 | 当前仓库状态 |
| :-: | :-: | :--- | :-: | :--- | :--- |
| **S1** | `#01–#10` | 引导、UTF-8 文本与核心 CLI 基座 | `L0 → L1` | `Progress = 10` 最小可用 CLI/文本语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`coreio..tapx`） |
| **S2** | `#11–#20` | 结构化数据、流式 XML、诊断与时钟 | `L1 → L2` | `Progress = 20` 实用数据处理与配置语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`jsonx..logx`） |
| **S3** | `#21–#30` | 二进制编解码、位打包、密码学、压缩与大数 | `L1–L2` | `Progress = 30` 二进制与密码编解码完备语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`binx..aeadx`） |
| **S4** | `#31–#40` | 自动机、文法分析、差异算法、时区与图算法 | `L1–L2` | `Progress = 40` 开发者工具与前端编译器就绪 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`globx..triex`） |
| **S5** | `#41–#50` | OS 自动化、进程编排、WAL 持久化与本地 IPC | `L3` | `Progress = 50` 完整单机系统与构建语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`walkx..jsonrpcx`） |
| **S6** | `#51–#60` | 网络编程与二进制/文本线协议栈 | `L4 → L5` | `Progress = 60` 生产级网络协议语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`dnsx..btx`） |
| **S7** | `#61–#70` | 并发控制、弹性调度与 CP/AP 分布式一致性 | `L5` | `Progress = 70` 生产后端与分布式系统语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`crawlerx..tx2pcx`） |
| **S8** | `#71–#80` | 存储引擎、全文检索与数据密集型系统 | `L1+L3+L5` | `Progress = 80` 数据库级存储与分析语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`bptreex..pgraphx`） |
| **S9** | `#81–#90` | 计算密集、媒体仿真、PTY 编辑器与原生边界 | `L6` | `Progress = 90` 全谱系通用系统/应用语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`tuix..ffix`） |
| **S10** | `#91–#100` | 语言工程、工具链（非强制自举）与多服务终考 | `L0–L6` | `Progress = 100` 工程完备通用编程语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`wasmx..plforgex`） |

---

## 文档导航 / Documentation

- 架构设计、宿主边界、15 类压力与评测契约：[docs/ARCHITECTURE.md](./docs/ARCHITECTURE.md)
- 完整 100 题总目录、里程碑与标准库复用 DAG：[docs/CATALOG.md](./docs/CATALOG.md)
- SPEC 与 Runner 一致性审计及验收边界：[docs/SPEC_RUNNER_AUDIT.md](./docs/SPEC_RUNNER_AUDIT.md)
- Stage 1 逐题精确规格书（`#01–#10`，`coreio`..`tapx`）：
  - [`#01 mininl`](./challenges/01-mininl/SPEC.md) · [`#02 utf8check`](./challenges/02-utf8check/SPEC.md) · [`#03 envsubst`](./challenges/03-envsubst/SPEC.md) · [`#04 headtail`](./challenges/04-headtail/SPEC.md) · [`#05 freqcount`](./challenges/05-freqcount/SPEC.md)
  - [`#06 multisort`](./challenges/06-multisort/SPEC.md) · [`#07 pathutil`](./challenges/07-pathutil/SPEC.md) · [`#08 csvkit`](./challenges/08-csvkit/SPEC.md) · [`#09 statcalc`](./challenges/09-statcalc/SPEC.md) · [`#10 tap-check`](./challenges/10-tap-check/SPEC.md)
- Stage 2 逐题精确规格书（`#11–#20`，`jsonx`..`logx`）：
  - [`#11 jsoncodec`](./challenges/11-jsoncodec/SPEC.md) · [`#12 cli-spec`](./challenges/12-cli-spec/SPEC.md) · [`#13 toml-cfg`](./challenges/13-toml-cfg/SPEC.md) · [`#14 json-patch`](./challenges/14-json-patch/SPEC.md) · [`#15 json-schema`](./challenges/15-json-schema/SPEC.md)
  - [`#16 mustache`](./challenges/16-mustache/SPEC.md) · [`#17 xml-stream`](./challenges/17-xml-stream/SPEC.md) · [`#18 grapheme-fmt`](./challenges/18-grapheme-fmt/SPEC.md) · [`#19 errdiag`](./challenges/19-errdiag/SPEC.md) · [`#20 structlog`](./challenges/20-structlog/SPEC.md)
- Stage 3 逐题精确规格书（`#21–#30`，`binx`..`aeadx`）：
  - [`#21 bincodec`](./challenges/21-bincodec/SPEC.md) · [`#22 checksum`](./challenges/22-checksum/SPEC.md) · [`#23 sha-hmac`](./challenges/23-sha-hmac/SPEC.md) · [`#24 cbor-codec`](./challenges/24-cbor-codec/SPEC.md) · [`#25 tar-arch`](./challenges/25-tar-arch/SPEC.md)
  - [`#26 bitpack-codec`](./challenges/26-bitpack-codec/SPEC.md) · [`#27 gzip-deflate`](./challenges/27-gzip-deflate/SPEC.md) · [`#28 png-codec`](./challenges/28-png-codec/SPEC.md) · [`#29 bigint-mod`](./challenges/29-bigint-mod/SPEC.md) · [`#30 aead-box`](./challenges/30-aead-box/SPEC.md)
- Stage 4 逐题精确规格书（`#31–#40`，`globx`..`triex`）：
  - [`#31 glob-match`](./challenges/31-glob-match/SPEC.md) · [`#32 thompson-re`](./challenges/32-thompson-re/SPEC.md) · [`#33 commonmark`](./challenges/33-commonmark/SPEC.md) · [`#34 jsonpath-eval`](./challenges/34-jsonpath-eval/SPEC.md) · [`#35 myers-diff`](./challenges/35-myers-diff/SPEC.md)
  - [`#36 chrono-tz`](./challenges/36-chrono-tz/SPEC.md) · [`#37 doc-fmt`](./challenges/37-doc-fmt/SPEC.md) · [`#38 depgraph`](./challenges/38-depgraph/SPEC.md) · [`#39 peg-parse`](./challenges/39-peg-parse/SPEC.md) · [`#40 aho-fuzzy`](./challenges/40-aho-fuzzy/SPEC.md)
- Stage 5 逐题精确规格书（`#41–#50`，`walkx`..`jsonrpcx`）：
  - [`#41 fswalk`](./challenges/41-fswalk/SPEC.md) · [`#42 fs-snap`](./challenges/42-fs-snap/SPEC.md) · [`#43 minibuild`](./challenges/43-minibuild/SPEC.md) · [`#44 minish`](./challenges/44-minish/SPEC.md) · [`#45 proc-supervise`](./challenges/45-proc-supervise/SPEC.md)
  - [`#46 tarbackup`](./challenges/46-tarbackup/SPEC.md) · [`#47 wal-kv`](./challenges/47-wal-kv/SPEC.md) · [`#48 bench-tap`](./challenges/48-bench-tap/SPEC.md) · [`#49 cdc-sync`](./challenges/49-cdc-sync/SPEC.md) · [`#50 jsonrpc-ipc`](./challenges/50-jsonrpc-ipc/SPEC.md)
- Stage 6 逐题精确规格书（`#51–#60`，`dnsx`..`btx`）：
  - [`#51 dns-wire`](./challenges/51-dns-wire/SPEC.md) · [`#52 http1-server`](./challenges/52-http1-server/SPEC.md) · [`#53 http1-client`](./challenges/53-http1-client/SPEC.md) · [`#54 resp-server`](./challenges/54-resp-server/SPEC.md) · [`#55 ws-server`](./challenges/55-ws-server/SPEC.md)
  - [`#56 l7-proxy`](./challenges/56-l7-proxy/SPEC.md) · [`#57 rudp-stream`](./challenges/57-rudp-stream/SPEC.md) · [`#58 noise-tunnel`](./challenges/58-noise-tunnel/SPEC.md) · [`#59 mqtt-broker`](./challenges/59-mqtt-broker/SPEC.md) · [`#60 bittorrent-peer`](./challenges/60-bittorrent-peer/SPEC.md)
- Stage 7 逐题精确规格书（`#61–#70`，`crawlerx`..`tx2pcx`）：
  - [`#61 polite-crawler`](./challenges/61-polite-crawler/SPEC.md) · [`#62 resil-gateway`](./challenges/62-resil-gateway/SPEC.md) · [`#63 lease-jobq`](./challenges/63-lease-jobq/SPEC.md) · [`#64 commit-log`](./challenges/64-commit-log/SPEC.md) · [`#65 supervise-tree`](./challenges/65-supervise-tree/SPEC.md)
  - [`#66 swim-gossip`](./challenges/66-swim-gossip/SPEC.md) · [`#67 delta-crdt`](./challenges/67-delta-crdt/SPEC.md) · [`#68 raft-kv`](./challenges/68-raft-kv/SPEC.md) · [`#69 mini-dynamo`](./challenges/69-mini-dynamo/SPEC.md) · [`#70 sharded-2pc`](./challenges/70-sharded-2pc/SPEC.md)
- Stage 8 逐题精确规格书（`#71–#80`，`bptreex`..`pgraphx`）：
  - [`#71 bptree-store`](./challenges/71-bptree-store/SPEC.md) · [`#72 lsm-store`](./challenges/72-lsm-store/SPEC.md) · [`#73 bm25-search`](./challenges/73-bm25-search/SPEC.md) · [`#74 columnar-ts`](./challenges/74-columnar-ts/SPEC.md) · [`#75 minisql`](./challenges/75-minisql/SPEC.md)
  - [`#76 mvcc-aries`](./challenges/76-mvcc-aries/SPEC.md) · [`#77 stream-window`](./challenges/77-stream-window/SPEC.md) · [`#78 git-pack`](./challenges/78-git-pack/SPEC.md) · [`#79 artifact-reg`](./challenges/79-artifact-reg/SPEC.md) · [`#80 prop-graph`](./challenges/80-prop-graph/SPEC.md)
- Stage 9 逐题精确规格书（`#81–#90`，`tuix`..`ffix`）：
  - [`#81 pty-editor`](./challenges/81-pty-editor/SPEC.md) · [`#82 svg-raster`](./challenges/82-svg-raster/SPEC.md) · [`#83 bvh-ray`](./challenges/83-bvh-ray/SPEC.md) · [`#84 wav-fft`](./challenges/84-wav-fft/SPEC.md) · [`#85 reactive-sheet`](./challenges/85-reactive-sheet/SPEC.md)
  - [`#86 physics2d`](./challenges/86-physics2d/SPEC.md) · [`#87 rv32im-emu`](./challenges/87-rv32im-emu/SPEC.md) · [`#88 elf64-audit`](./challenges/88-elf64-audit/SPEC.md) · [`#89 shm-ringbuf`](./challenges/89-shm-ringbuf/SPEC.md) · [`#90 c-ffi-bridge`](./challenges/90-c-ffi-bridge/SPEC.md)
- Stage 10 逐题精确规格书（`#91–#100`，`wasmx`..`plforgex`）：
  - [`#91 wasm1-vm`](./challenges/91-wasm1-vm/SPEC.md) · [`#92 miniml-tc`](./challenges/92-miniml-tc/SPEC.md) · [`#93 miniml-wasm`](./challenges/93-miniml-wasm/SPEC.md) · [`#94 cst-fmtlint`](./challenges/94-cst-fmtlint/SPEC.md) · [`#95 lsp-server`](./challenges/95-lsp-server/SPEC.md)
  - [`#96 pubgrub-pkg`](./challenges/96-pubgrub-pkg/SPEC.md) · [`#97 hermetic-build`](./challenges/97-hermetic-build/SPEC.md) · [`#98 auth-gateway`](./challenges/98-auth-gateway/SPEC.md) · [`#99 obs-telemetry`](./challenges/99-obs-telemetry/SPEC.md) · [`#100 plforge`](./challenges/100-plforge/SPEC.md)

---

## 仓库与许可证 / Repository & License

- **GitHub Repository**: <https://github.com/JDK8u341/what-your-pl-needs>
- **License**: Licensed under the [Apache License, Version 2.0](./LICENSE) (`Apache-2.0`).
