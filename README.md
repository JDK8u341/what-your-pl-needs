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
│   ├── 01-mininl/SPEC.md         # Stages 1–4 (#01–#40) 已就绪；Stages 5–10 按阶段陆续落地
│   ├── ...
│   └── 40-aho-fuzzy/SPEC.md
└── reference/
    └── go/                       # 净室 Go 参考实现（S1 coreio..tapx + S2 jsonx..logx + S3 binx..aeadx + S4 globx..triex，附 wypn.toml）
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

*(Windows PowerShell 可输出 `..\wypn.exe`，下文统一以 `wypn` 指代。)*

### 2. 查看已注册挑战列表

```bash
wypn list
```

### 3. 在净室 Go 参考实现上运行 Stages 1–4（`#01–#40`，`Passed = 40/40, Progress = 40`）

```bash
wypn run --config reference/go/wypn.toml --only 1-40 --report report.json
```

常用调试选项：
- 仅跑单题或子集：`wypn test 1,17,30,32,40 --config reference/go/wypn.toml` 或 `wypn test 31-40 --config reference/go/wypn.toml`
- 跳过压力测试（开发期快速跑功能回归）：`wypn run --config reference/go/wypn.toml --only 1-40 --skip-stress`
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
wypn run --config path/to/your-pl/wypn.toml --only 1-40 --report mylang-report.json
```

---

## 十阶段演进路线与当前实现状态 / 10-Stage Roadmap

| 阶段 | 题号 | 主题 | 宿主原语层 | `Progress` 里程碑 | 当前仓库状态 |
| :-: | :-: | :--- | :-: | :--- | :--- |
| **S1** | `#01–#10` | 引导、UTF-8 文本与核心 CLI 基座 | `L0 → L1` | `Progress = 10` 最小可用 CLI/文本语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`coreio..tapx`） |
| **S2** | `#11–#20` | 结构化数据、流式 XML、诊断与时钟 | `L1 → L2` | `Progress = 20` 实用数据处理与配置语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`jsonx..logx`） |
| **S3** | `#21–#30` | 二进制编解码、位打包、密码学、压缩与大数 | `L1–L2` | `Progress = 30` 二进制与密码编解码完备语言 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`binx..aeadx`） |
| **S4** | `#31–#40` | 自动机、文法分析、差异算法、时区与图算法 | `L1–L2` | `Progress = 40` 开发者工具与前端编译器就绪 | **已落地**（`SPEC.md` + `runner` 套件 + `reference/go`：`globx..triex`） |
| **S5** | `#41–#50` | OS 自动化、进程编排、WAL 持久化与本地 IPC | `L3` | `Progress = 50` 完整单机系统与构建语言 | 蓝图已定稿 |
| **S6** | `#51–#60` | 网络编程与二进制/文本线协议栈 | `L4 → L5` | `Progress = 60` 生产级网络协议语言 | 蓝图已定稿 |
| **S7** | `#61–#70` | 并发控制、弹性调度与 CP/AP 分布式一致性 | `L5` | `Progress = 70` 生产后端与分布式系统语言 | 蓝图已定稿 |
| **S8** | `#71–#80` | 存储引擎、全文检索与数据密集型系统 | `L1+L3+L5` | `Progress = 80` 数据库级存储与分析语言 | 蓝图已定稿 |
| **S9** | `#81–#90` | 计算密集、媒体仿真、PTY 编辑器与原生边界 | `L6` | `Progress = 90` 全谱系通用系统/应用语言 | 蓝图已定稿 |
| **S10** | `#91–#100` | 语言工程、工具链（非强制自举）与多服务终考 | `L0–L6` | `Progress = 100` 工程完备通用编程语言 | 蓝图已定稿 |

---

## 文档导航 / Documentation

- 架构设计、宿主边界、15 类压力与评测契约：[docs/ARCHITECTURE.md](./docs/ARCHITECTURE.md)
- 完整 100 题总目录、里程碑与标准库复用 DAG：[docs/CATALOG.md](./docs/CATALOG.md)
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

---

## 仓库与许可证 / Repository & License

- **GitHub Repository**: <https://github.com/JDK8u341/what-your-pl-needs>
- **License**: Licensed under the [Apache License, Version 2.0](./LICENSE) (`Apache-2.0`).
