# What Your PL Needs — 100 题完整选型总目录（CATALOG）

> 本文档收录经两轮交叉审查验证的 **`#01–#100` 完整挑战目录**、十阶段 `Progress` 里程碑、标准库无环复用 DAG 与 15 类设计压力速查索引。  
> 宿主原语边界（`L0–L6` 君子协定）、设计压力定义（`DP-01..DP-15`）与 `wypn` 两道门禁黑盒测试契约详见 [ARCHITECTURE.md](./ARCHITECTURE.md)。

---

## 1. 阅读与使用指南

- **实现进度说明**：
  - **Stages 1–10（`#01–#100`）**：全套 100 道挑战的逐题精确规格书（含范式无关伪代码）、`wypn` 自动化测试套件与净室 Go 参考实现（`coreio..plforgex`，Stage 9 `#89–#90` 附嵌入式 C 夹具，`Passed = 100/100, Progress = 100`）已全部落地，表中题号均可直接跳转至对应 `SPEC.md`。
- **如何读表**：宿主能力按阶段逐步开放，单题只列所需层级，不要求每题都用到已开放的所有能力。压力维度与建议复用项以各题 `SPEC.md` 为准；复用依赖只指向较早的题（`dep < id`），不检查被测语言的内部实现。

---

## 2. 十阶段 `Progress` 里程碑地图

| 阶段 | 题号区间 | 阶段主题 | 解锁宿主层 | `Progress` 里程碑定义 |
| :-: | :-: | :--- | :-: | :--- |
| **Stage 1** | `#01–#10` | 引导、UTF-8 文本与核心 CLI 基座 | `L0 → L1` | **`Progress = 10`**：最小可用 CLI 与核心文本/集合语言 |
| **Stage 2** | `#11–#20` | 结构化数据、流式 XML、诊断与时钟 | `L1 → L2` | **`Progress = 20`**：实用数据工程、配置治理与源码诊断语言 |
| **Stage 3** | `#21–#30` | 二进制编解码、位打包、密码学、压缩与大数 | `L1–L2` | **`Progress = 30`**：二进制位精确、压缩、图像与现代对称加密完备语言 |
| **Stage 4** | `#31–#40` | 自动机、文法分析、差异算法、时区与图算法 | `L1–L2` | **`Progress = 40`**：自动机、形式文法、差异引擎与开发者前端工具就绪 |
| **Stage 5** | `#41–#50` | OS 自动化、进程编排、WAL 持久化与本地 IPC | `L3` | **`Progress = 50`**：完整单机系统、进程编排、崩溃安全存储与本地 IPC 语言（过半里程碑） |
| **Stage 6** | `#51–#60` | 网络编程与二进制/文本线协议栈 | `L4 → L5` | **`Progress = 60`**：生产级网络通信、现代加密握手与线协议栈语言 |
| **Stage 7** | `#61–#70` | 并发控制、弹性调度与 CP/AP 分布式一致性 | `L5` | **`Progress = 70`**：高并发后端与 CP/AP 全谱系分布式系统语言 |
| **Stage 8** | `#71–#80` | 存储引擎、全文检索与数据密集型系统 | `L1+L3+L5` | **`Progress = 80`**：数据库级存储引擎、检索与大规模数据密集型语言 |
| **Stage 9** | `#81–#90` | 计算密集、媒体仿真、PTY 编辑器与原生边界 | `L6` | **`Progress = 90`**：图形、音频、终端交互、物理/ISA 仿真与跨语言原生 FFI 全谱系语言 |
| **Stage 10** | `#91–#100` | 语言工程、工具链（非强制自举）与多服务终考 | `L0–L6` | **`Progress = 100`**：工程完备通用编程语言（语言工具链、供应链与多服务混沌大考全线通关） |

---

## 3. 前半程目录（#01–#50：单机全栈与标准库基座）

| #ID | 名称（中文 / 代号） | 阶段 | 宿主层 | 唯一核心新能力突破 | 刻意压力 | 复用前置 | 黑盒验收核心预言机 |
| :-: | :--- | :-: | :-: | :--- | :--- | :--- | :--- |
| [`#01`](../challenges/01-mininl/SPEC.md) | 流式行号过滤器 (`mininl`) | S1 | `L0` | 最小引导、整数格式化、常数内存流式 stdio（兼作零参数基线校准） | `DP-01/03/06` | 无 | POSIX `nl` 语义 + 40MB 流式 RSS 门限 |
| [`#02`](../challenges/02-utf8check/SPEC.md) | UTF-8 严格校验与消毒流 (`utf8check`) | S1 | `L0` | 原始字节与 Unicode 标量分离、位级 UTF-8 解码与损坏重同步 | `DP-02/06` | `#01` | RFC 3629 + Markus Kuhn `UTF-8-test.txt` |
| [`#03`](../challenges/03-envsubst/SPEC.md) | 环境变量模板展开器 (`envsubst`) | S1 | `L1` | `argv`/`env` 读取、空值 vs 未定义语义、单遍转义扫描 | `DP-04` | `#01,#02` | POSIX 参数展开子集（`${V}`, `:-`, `:?`, `$$`） |
| [`#04`](../challenges/04-headtail/SPEC.md) | 多文件窗口与环形缓冲 (`headtail`) | S1 | `L1` | 常规文件 I/O、OS 错误传播、确定性 FD 关闭、有界环形缓冲 | `DP-06/07` | `#01,#02` | POSIX `head`/`tail` + 低 `ulimit -n` 多文件句柄压测 |
| [`#05`](../challenges/05-freqcount/SPEC.md) | 高基数哈希频次统计器 (`freqcount`) | S1 | `L1` | 关联容器（哈希表/平衡树）、散列抗退化与确定性二级排序输出 | `DP-01/12` | `#01,#02` | 高基数唯一键 + 碰撞键比例缩放门 |
| [`#06`](../challenges/06-multisort/SPEC.md) | 多键稳定排序与去重器 (`multisort`) | S1 | `L1` | 一等比较器/参数化序关系、$O(n\log n)$ 稳定排序、复合键比较 | `DP-01` | `#01,#02,#05` | POSIX `sort`/`uniq` + 病态稳定性向量 |
| [`#07`](../challenges/07-pathutil/SPEC.md) | 路径规范化与 URL 解析 (`pathutil`) | S1 | `L1` | 结构化记录/可选值、词法路径越狱沙盒防护、RFC 3986 URL 解析 | `DP-02/04` | `#01,#02,#05` | RFC 3986 §5.4 + WPT `urltestdata` 核心集 |
| [`#08`](../challenges/08-csvkit/SPEC.md) | 流式 RFC 4180 CSV 处理器 (`csvkit`) | S1 | `L1` | 跨行引号状态机流式解析、列投影与流式哈希连接 | `DP-01/06` | `#01,#02,#05,#06` | RFC 4180 黄金向量 + 50MB 常量内存流 |
| [`#09`](../challenges/09-statcalc/SPEC.md) | 数值稳定统计与定点账本 (`statcalc`) | S1 | `L1` | Welford 在线方差、Kahan 补偿求和、IEEE-754 边界与 64 位定点十进制 | `DP-14` | `#01,#06,#08` | 高偏移抗抵消向量 + `NaN`/`Inf` + 精确分币账本 |
| [`#10`](../challenges/10-tap-check/SPEC.md) | TAP v14 解析与断言基座 (`tap-check`) | S1 | `L1` | 首个多模块包组织、缩进层级解析、语言内可复用断言发射库 | `DP-04/15` | `#01,#02,#05` | TAP Version 14 官方规范语料 |
| [`#11`](../challenges/11-jsoncodec/SPEC.md) | 严格 RFC 8259 JSON 编解码 (`jsoncodec`) | S2 | `L1` | 异构递归值树、递归下降防爆栈、UTF-16 代理对、RFC 8785 JCS 规范化 | `DP-02/03/14` | `#01,#02,#05,#06,#09` | `nst/JSONTestSuite` (`y_`/`n_`/`i_`) + JCS |
| [`#12`](../challenges/12-cli-spec/SPEC.md) | 声明式 CLI 参数与子命令 (`cli-spec`) | S2 | `L1` | 模式驱动配置绑定、类型校验强转、子命令路由与自动帮助生成 | `DP-04` | `#03,#05,#11` | JSON CLI Spec 驱动 + POSIX/GNU 选项边界 |
| [`#13`](../challenges/13-toml-cfg/SPEC.md) | TOML v1.0 配置与分层合并 (`toml-cfg`) | S2 | `L1` | 路径索引嵌套树构建、重定义冲突检测、本地日期字面量与来源追踪 | `DP-04/13` | `#02,#05,#11,#12` | 官方 `toml-lang/toml-test` v1.0 编解码套件 |
| [`#14`](../challenges/14-json-patch/SPEC.md) | JSON Pointer 与原子补丁 (`json-patch`) | S2 | `L1` | 全有或全无事务回滚（CoW/持久共享/撤销日志）与深结构相等 | `DP-04/13` | `#11,#12` | RFC 6901/6902 + `json-patch-tests` + 原子回滚 |
| [`#15`](../challenges/15-json-schema/SPEC.md) | JSON Schema 核心校验器 (`json-schema`) | S2 | `L1` | 自引用 `$ref` 循环图解引用与防环、布尔组合子、全量错误路径聚合 | `DP-03/04/13` | `#02,#05,#06,#11,#12,#14` | `JSON-Schema-Test-Suite` Draft 2020-12 核心集 |
| [`#16`](../challenges/16-mustache/SPEC.md) | Mustache 逻辑无关模板 (`mustache`) | S2 | `L1` | 词法上下文栈查找、动态定界符切换、缩进保留递归局部模板 | `DP-03/04` | `#01,#02,#11,#12` | 官方 `mustache/spec` 全套 JSON 向量 |
| [`#17`](../challenges/17-xml-stream/SPEC.md) | 流式 XML 1.0 拉取解析 (`xml-stream`) | S2 | `L1` | StAX 拉取事件流、混合内容、`xmlns` 词法作用域栈、Billion-Laughs 防护与 C14N | `DP-02/03/06` | `#01,#02,#05,#06,#11,#12` | W3C/OASIS XML 1.0 核心集 + 50MB 常数 RSS + DTD 炸弹拒收 |
| [`#18`](../challenges/18-grapheme-fmt/SPEC.md) | Unicode 字素簇与宽字符排版 (`grapheme-fmt`) | S2 | `L1` | UCD 区间二分查表状态机、UAX #29 扩展字素簇与东亚双宽排版对齐 | `DP-01/02` | `#01,#02,#12` | Unicode UAX #29 官方 `GraphemeBreakTest.txt` |
| [`#19`](../challenges/19-errdiag/SPEC.md) | 源码跨度结构化诊断渲染 (`errdiag`) | S2 | `L1` | 字节偏移↔显示列几何投影、多行重叠跨度渲染与 SARIF/JSON 导出 | `DP-02/04` | `#02,#06,#11,#12,#18` | 多字节/Tab/EOF/重叠跨度黄金快照 + `NO_COLOR` |
| [`#20`](../challenges/20-structlog/SPEC.md) | 结构化日志与时钟/UUIDv7 (`structlog`) | S2 | `L2` | 可注入宿主时钟/CSPRNG 抽象、RFC 9562 UUIDv7 位打包、多目标轮转 | `DP-05/07/15` | `#01,#03,#05,#11,#12,#13` | RFC 9562 App. A.6 + 虚拟时钟注入 + 轮转校验 |
| [`#21`](../challenges/21-bincodec/SPEC.md) | RFC 4648 二进制编码与转储 (`bincodec`) | S3 | `L1` | 原始字节切片、跨 5/6/8-bit 位移掩码与规范尾位零严格校验 | `DP-02/05/06` | `#01,#12` | RFC 4648 §10 向量 + `0x00–0xFF` + 非规范拒收 |
| [`#22`](../challenges/22-checksum/SPEC.md) | 流式 CRC-32 与 Adler-32 (`checksum`) | S3 | `L1` | 32 位无符号模运算、256 项伽罗瓦查表优化与增量三段式累加器 | `DP-05/06` | `#01,#12,#21` | IEEE `0xCBF43926` / CRC-32C / RFC 1950 Adler-32 |
| [`#23`](../challenges/23-sha-hmac/SPEC.md) | SHA-256 / HMAC / HKDF (`sha-hmac`) | S3 | `L1` | 密码学循环右移、512-bit 长度填充、32 位回绕压缩与常数时间比对 | `DP-05/06` | `#01,#12,#21` | NIST FIPS 180-4 + RFC 4231 + RFC 5869 向量 |
| [`#24`](../challenges/24-cbor-codec/SPEC.md) | RFC 8949 CBOR 二进制编解码 (`cbor-codec`) | S3 | `L1` | 二进制变长帧头、显式大端拆装、IEEE-754 float16/32/64 位级互转 | `DP-05/08` | `#09,#11,#12,#21` | RFC 8949 `cbor/test-vectors` + 畸形长度防越界 |
| [`#25`](../challenges/25-tar-arch/SPEC.md) | POSIX USTAR 归档编解码 (`tar-arch`) | S3 | `L1` | 512 字节定长块记录布局、八进制头校验、归档 Zip-Slip 路径越狱防御 | `DP-02/05/06` | `#01,#06,#07,#11,#12,#21` | POSIX.1-1988 USTAR + 系统 `tar` 互操作 + Zip-Slip 拒收 |
| [`#26`](../challenges/26-bitpack-codec/SPEC.md) | 位流、LEB128/Varint 与霍夫曼 (`bitpack-codec`) | S3 | `L1` | 非对齐 LSB/MSB 位流、u/s LEB128 & ZigZag（含 Wasm 超长拒收）、二叉最小堆与规范霍夫曼 | `DP-05/08/12` | `#01,#05,#06,#12,#21` | Wasm/DWARF LEB128 + ZigZag + RFC 1951 §3.2.2 表 |
| [`#27`](../challenges/27-gzip-deflate/SPEC.md) | DEFLATE / Gzip / Zlib 引擎 (`gzip-deflate`) | S3 | `L1` | 32KB LZ77 滑动窗口哈希链、重叠回指拷贝、动态霍夫曼与多成员流 | `DP-05/06/12` | `#01,#12,#21,#22,#26` | RFC 1951/1952/1950 + 系统 `gzip`/`zlib` 互操作 + 解压炸弹拦截 |
| [`#28`](../challenges/28-png-codec/SPEC.md) | W3C PNG 图像解码与编码器 (`png-codec`) | S3 | `L1` | 稠密二维像素缓冲、1/2/4/16-bit 打包像素、Paeth 滤镜与 Adam7 交错 | `DP-05/12` | `#12,#21,#22,#23,#27` | W3C PNG + `PngSuite` 全集校验 |
| [`#29`](../challenges/29-bigint-mod/SPEC.md) | 多字长 BigInt 与模幂引擎 (`bigint-mod`) | S3 | `L1` | 净室多 Limb 大整数（Knuth 除法/Karatsuba/欧几里得 GCD/模幂）与有理数 | `DP-05/14` | `#09,#12,#21` | 4096-bit 算术与模幂向量（君子协定：自研算术/GCD/模幂） |
| [`#30`](../challenges/30-aead-box/SPEC.md) | ChaCha20-Poly1305 AEAD (`aead-box`) | S3 | `L2` | $2^{130}-5$ 素域模运算、ARX 流密码与先验认证加密（Fail-Closed） | `DP-05/06/14` | `#12,#20,#21,#23,#29` | RFC 8439 + Wycheproof + 1-bit 篡改全拒绝 |
| [`#31`](../challenges/31-glob-match/SPEC.md) | 线性 Glob 与 `.gitignore` (`glob-match`) | S4 | `L1` | 线性时间通配符匹配（消除 `*` 指数回溯）与有序 `!` 否定覆盖 | `DP-01` | `#02,#07,#12` | Git `gitignore` 向量 + `*a*a...b` & `**/a/**/b` 线性门限 |
| [`#32`](../challenges/32-thompson-re/SPEC.md) | Thompson NFA 正则与 `grep` (`thompson-re`) | S4 | `L1` | 正则编译至 NFA/PikeVM 状态图、世代标记 $\epsilon$-闭包与子匹配捕获 | `DP-01/03/13` | `#01,#02,#11,#12,#19` | POSIX/RE2 向量 + Russ Cox `a?^30 a^30` & `(a+)+b` 门限 |
| [`#33`](../challenges/33-commonmark/SPEC.md) | CommonMark Markdown 编译器 (`commonmark`) | S4 | `L1` | 两阶段 AST 编译（块级树 + 行内定界符栈消解）与 HTML5 转义渲染 | `DP-01/03` | `#02,#05,#07,#11,#12` | CommonMark 0.31.2 核心黄金集 + 5k 定界符防二次退化门 |
| [`#34`](../challenges/34-jsonpath-eval/SPEC.md) | RFC 9535 JSONPath 求值器 (`jsonpath-eval`) | S4 | `L1` | Pratt 优先级爬升表达式解析、树遍历解释器与三值类型过滤 | `DP-03/04/14` | `#02,#11,#12,#14,#19,#32` | RFC 9535 合规测试向量 + 静态三值类型拒收 + 精确十进制比对 |
| [`#35`](../challenges/35-myers-diff/SPEC.md) | Myers 文本差分与补丁引擎 (`myers-diff`) | S4 | `L1` | Myers $O(ND)$ 最短编辑图搜索与路径回溯、原子 Unified Patch 应用 | `DP-01/04/12` | `#01,#02,#05,#12` | 2 万行低差异往返 + 冲突零脏写原子回滚校验 |
| [`#36`](../challenges/36-chrono-tz/SPEC.md) | 公历/TZif 时区与 Cron 求解 (`chrono-tz`) | S4 | `L2` | Hinnant 64 位历法与 ISO 周、RFC 9636 TZif v2/v3 + POSIX TZ、跨 DST 跳跃 Cron | `DP-01/04/05` | `#11,#12,#20,#21,#24` | RFC 3339 + 离线 TZif v2/v3 夹具 + 30 分 DST 缺口/折叠 + `2096→2104` 跨世纪闰年 |
| [`#37`](../challenges/37-doc-fmt/SPEC.md) | Wadler-Lindig 最优断行器 (`doc-fmt`) | S4 | `L1` | 代数文档布局组合子 IR、显式栈有界前瞻断行与幂等 JSON/TOML 格式化 | `DP-01/02/03` | `#11,#12,#13,#18` | 500 层深嵌套 `Group` 线性时间门限 + CJK 宽字符 + JSON/TOML 幂等快照 |
| [`#38`](../challenges/38-depgraph/SPEC.md) | 依赖图与 Tarjan SCC 引擎 (`depgraph`) | S4 | `L1` | 严格非递归显式栈 Tarjan SCC、最小堆字典序 Kahn、最小环见证与关键路径 | `DP-01/03/04` | `#05,#06,#11,#12,#26` | 2 万深链防爆栈 + 多 SCC/自环/等权关键路径字典序基准 |
| [`#39`](../challenges/39-peg-parse/SPEC.md) | PEG 文法与 Packrat 元解析 (`peg-parse`) | S4 | `L1` | 文法即数据元解析、Packrat 记忆化 `(rule,pos)`、Tarjan 静态左递归检测与最远报错 | `DP-01/03/04` | `#02,#05,#06,#11,#12,#19,#38` | 61B 30 层指数回溯线性门限 + 直接/间接左递归拒收 + `#19` 诊断 |
| [`#40`](../challenges/40-aho-fuzzy/SPEC.md) | Aho-Corasick 与模糊前缀树 (`aho-fuzzy`) | S4 | `L1` | 扁平池流式 Aho-Corasick 自动机、压缩基数树与 Unicode 标量有界 OSA 纠错 | `DP-01/02/12` | `#01,#02,#05,#06,#12` | 2,000 模式 2MB 单遍流式扫描 + 2 万词压缩基数树与 OSA 模糊排位 |
| [`#41`](../challenges/41-fswalk/SPEC.md) | 安全目录遍历与文件搜索 (`fswalk`) | S5 | `L1` | 目录树遍历、`(dev,ino)` / Win 文件 ID 符号链接环检测与层级 `.gitignore` | `DP-07/13` | `#06,#07,#12,#31,#32` | 符号链接自环/互环 + 200 层深目录 FD 上限 |
| [`#42`](../challenges/42-fs-snap/SPEC.md) | 内容寻址目录 Merkle 快照 (`fs-snap`) | S5 | `L1` | 元数据快路径缓存 vs 全量 SHA-256 验证、内容哈希重命名推断与快照差分 | `DP-06/11` | `#05,#11,#12,#23,#41` | 同秒等长字节篡改检测 + 跨目录重命名精确识别 |
| [`#43`](../challenges/43-minibuild/SPEC.md) | DAG 增量构建任务运行器 (`minibuild`) | S5 | `L3` | 子进程派生、本地串行非密封 DAG 调度与输入+配方 SHA-256 缓存失效 | `DP-04/07/13/15` | `#03,#12,#13,#19,#23,#31,#38,#41,#42` | 增量跳过、命令变更重跑、环依赖拒收与非零中止 |
| [`#44`](../challenges/44-minish/SPEC.md) | 管道与重定向迷你 Shell (`minish`) | S5 | `L3` | 匿名管道与 FD 重定向编排、POSIX 引号展开、`SIGPIPE` 与僵尸进程回收 | `DP-07/08` | `#03,#07,#31,#41,#43` | 多级管道防死锁、`yes \| head` 断管清理与重定向语料 |
| [`#45`](../challenges/45-proc-supervise/SPEC.md) | 双管道超时信号进程监督器 (`proc-supervise`) | S5 | `L3` | 单子进程双管道（`stdout`+`stderr`）防 64KB 死锁、`SIGTERM→SIGKILL` 与进程组清理 | `DP-07/09` | `#11,#12,#20,#43` | 1MB stderr 先写防死锁 + 孤儿孙进程清零检验 |
| [`#46`](../challenges/46-tarbackup/SPEC.md) | 增量压缩加密目录备份 (`tarbackup`) | S5 | `L3` | 10+ 模块协同、临时文件原子替换、增量墓碑清单与符号链接逃逸拦截 | `DP-06/11/15` | `#07,#11,#12,#23,#25,#27,#30,#31,#41,#42` | 系统 `tar -xzf` 互操作 + 符号链接越狱拦截 |
| [`#47`](../challenges/47-wal-kv/SPEC.md) | 崩溃安全 Bitcask WAL 键值库 (`wal-kv`) | S5 | `L3` | 追加 WAL + `fsync`、单次 `seek` 读、CRC 撕裂写恢复、`flock` 单写者与压实 | `DP-07/11/12` | `#05,#12,#20,#22,#24,#41` | `SIGKILL` 硬杀 + 尾字节截断/翻转故障注入 + 压实 |
| [`#48`](../challenges/48-bench-tap/SPEC.md) | 多进程测试与统计基准框架 (`bench-tap`) | S5 | `L3` | 子进程测试隔离编排、TAP v14 + JUnit XML（`#17`）报表与分位数回归检测 | `DP-07/14/15` | `#06,#09,#10,#11,#12,#13,#17,#20,#31,#41,#45` | 混合通过/崩溃/挂起套件 + 固定样本分位数精确校验 |
| [`#49`](../challenges/49-cdc-sync/SPEC.md) | FastCDC 内容分块与同步 (`cdc-sync`) | S5 | `L3` | 64 位 Gear 滚动哈希内容定义分块（FastCDC）、位移不变去重与增量重建 | `DP-05/06/12` | `#04,#05,#12,#21,#23,#24` | 头部插 1 字节 >90% 块复用率 + SHA-256 还原 |
| [`#50`](../challenges/50-jsonrpc-ipc/SPEC.md) | 帧化 JSON-RPC 2.0 本地 IPC (`jsonrpc-ipc`) | S5 | `L3` | `Content-Length` 字节流帧化、乱序请求/响应关联、批处理与半关闭退出 | `DP-07/08/15` | `#01,#11,#12,#20,#45,#47` | JSON-RPC 2.0 + 1 字节滴灌/粘包/乱序管线 |

---

## 4. 后半程目录（#51–#100：网络、分布式、存储、交互与工程完备）

| #ID | 名称（中文 / 代号） | 阶段 | 宿主层 | 唯一核心新能力突破 | 刻意压力 | 核心复用前置 | 黑盒验收核心预言机 |
| :-: | :--- | :-: | :-: | :--- | :--- | :--- | :--- |
| [`#51`](../challenges/51-dns-wire/SPEC.md) | DNS 线协议与 UDP/TCP 解析客户端 (`dns-wire`) | S6 | `L2+L4` | 无状态 UDP 位域报文、压缩指针防环解压、超时重试与 `TC=1` TCP 回退 | `DP-03/05/08` | `#11,#12,#20,#24` | 本地双栈 Mock DNS + RFC 1035 + 指针环 DoS（直连原始 Socket） |
| [`#52`](../challenges/52-http1-server/SPEC.md) | RFC 9112 HTTP/1.1 服务端 (`http1-server`) | S6 | `L4+L5` | TCP 增量流分帧、`Keep-Alive`/`chunked`/`Range`/`ETag` 与防请求走私 | `DP-07/08/09` | `#07,#12,#20,#23,#27` | 1B 滴灌/流水线/6 类走私对抗 Socket 套件 + `gzip` 互验 |
| [`#53`](../challenges/53-http1-client/SPEC.md) | HTTP/1.1 连接池与流式客户端 (`http1-client`) | S6 | `L1+L4` | 出站连接池复用、陈旧 `FIN` 透明重试、重定向环检测与 RFC 6265 Cookie | `DP-06/07/08` | `#07,#11,#12,#23,#27,#51,#52` | Mock 建连审计 + 50MB 流（`M_base+24MB`）+ Cookie 矩阵 |
| [`#54`](../challenges/54-resp-server/SPEC.md) | Redis 兼容服务器（RESP2/3） (`resp-server`) | S6 | `L3+L4+L5` | 高扇入二进制安全命令复用、原子 `MULTI`/`EXEC`、TTL 过期与 AOF 恢复 | `DP-02/08/09/11` | `#04,#05,#12,#20,#47` | `redis-py` + 1k Pipeline + 20 并发 `INCR` + `SIGKILL` AOF |
| [`#55`](../challenges/55-ws-server/SPEC.md) | RFC 6455 WebSocket 服务端 (`ws-server`) | S6 | `L4+L5` | HTTP→WS 协议升级、交错控制/分片帧、跨帧流式 UTF-8（含 SHA-1 辅助） | `DP-02/08/09` | `#02,#21,#23,#24,#52` | **Autobahn\|Testsuite**（300+ 用例 JSON 报告） |
| [`#56`](../challenges/56-l7-proxy/SPEC.md) | L7 反向代理与负载均衡器 (`l7-proxy`) | S6 | `L4+L5` | 双向流式 Socket 桥接、慢读背压传播、Hop-by-Hop 剥离与主动健康摘除 | `DP-06/07/09` | `#12,#13,#20,#52,#53` | 3 故障上游 + 30MB 慢读（`M_base+24MB`）+ 断连 FD 归零 |
| [`#57`](../challenges/57-rudp-stream/SPEC.md) | UDP 可靠有序会话传输层 (`rudp-stream`) | S6 | `L4+L5` | 丢包/乱序网络上的滑动窗口、超时重传与乱序重组（LRCP / QUIC 核） | `DP-08/09/10` | `#20,#22,#24,#51` | 固定种子 UDP 混沌代理（15% 丢包/20% 乱序）+ SHA-256 校验 |
| [`#58`](../challenges/58-noise-tunnel/SPEC.md) | X25519 与 Noise_XX 加密信道 (`noise-tunnel`) | S6 | `L2+L4` | $GF(2^{255}-19)$ X25519 蒙哥马利阶梯 + Noise_XX 双向认证握手/Rekeying | `DP-05/08/14` | `#21,#23,#24,#29,#30,#52` | **RFC 7748 + `cacophony`/`snow`** 向量 + 跨实现实时隧道 |
| [`#59`](../challenges/59-mqtt-broker/SPEC.md) | MQTT 3.1.1 物联网消息代理 (`mqtt-broker`) | S6 | `L3+L4+L5` | QoS 0/1/2 多步确认状态机、主题通配符前缀树与 LWT 遗嘱触发 | `DP-08/09/11` | `#20,#26,#40,#47,#54` | Eclipse Paho 客户端 + **OASIS MQTT 3.1.1** 互操作套件 |
| [`#60`](../challenges/60-bittorrent-peer/SPEC.md) | BitTorrent BEP 3 对等客户端 (`bittorrent-peer`) | S6 | `L1+L4+L5` | 多 Peer 分片调度、逐片 SHA-1 拜占庭投毒隔离与稀疏随机写拼装 | `DP-07/09/10` | `#06,#12,#24,#53,#55` | 离线 Swarm（含投毒/掉线节点）+ 双向做种验真 |
| [`#61`](../challenges/61-polite-crawler/SPEC.md) | 礼貌有界并发网页爬虫 (`polite-crawler`) | S7 | `L3+L4+L5` | 结构化并发池、有界防死锁背压、域名礼貌限速与环图终止检测 | `DP-07/09/13` | `#06,#07,#11,#31,#32,#47,#53` | 400 页环图 Mock + 并发/`0.9×` 限速审计 + `SIGTERM` 续爬 |
| [`#62`](../challenges/62-resil-gateway/SPEC.md) | 限流、熔断与舱壁弹性网关 (`resil-gateway`) | S7 | `L2+L4+L5` | 令牌桶/滑动窗、三态熔断与 `Half-Open` 单探针、过载卸载 | `DP-09/10` | `#13,#20,#56` | 多相故障上游 + `/_clock/advance` 虚拟时钟 + 50 并发单探针 |
| [`#63`](../challenges/63-lease-jobq/SPEC.md) | 持久化租赁任务队列调度器 (`lease-jobq`) | S7 | `L2+L3+L4+L5` | `lease_token` 租约所有权防重提交、优先级/延迟双堆、退避重试与 DLQ | `DP-09/10/11` | `#11,#20,#26,#47,#52` | 虚拟时钟推进 + Worker 强杀旧 ACK 拒收 + Broker `SIGKILL` |
| [`#64`](../challenges/64-commit-log/SPEC.md) | 分区追加提交日志（Mini-Kafka） (`commit-log`) | S7 | `L1+L3+L4+L5` | 分段日志滚动、稀疏偏移二分索引、多速率消费者组解耦与顺序零拷贝 | `DP-06/09/11/12` | `#22,#24,#41,#47,#54` | 5 万条多段滚动（`M_base+32MB`）+ 尾损坏 `SIGKILL` 恢复 |
| [`#65`](../challenges/65-supervise-tree/SPEC.md) | 容错监督树与邮箱运行器 (`supervise-tree`) | S7 | `L3+L4+L5` | 范式无关故障隔离边界、三策略重启（`one_for_one`/`all`/`rest`）与熔断升级 | `DP-07/09/13` | `#11,#20,#38,#45,#50` | RPC 故障注入树 + 频率熔断升级 + 零孤儿关停 |
| [`#66`](../challenges/66-swim-gossip/SPEC.md) | SWIM Gossip 成员与广播节点 (`swim-gossip`) | S7 | `L2+L5` | 去中心化传染病扩散成本控制、`incarnation` 嫌疑状态机与故障传播 | `DP-01/09/10` | `#05,#11,#20` | **Jepsen Maelstrom** 25 节点分区广播（`<30 msgs/op`） |
| [`#67`](../challenges/67-delta-crdt/SPEC.md) | Delta-CRDT 离线协作同步引擎 (`delta-crdt`) | S7 | `L5` | 半格代数合并定律、因果点上下文与 RGA 并发序列文本强最终收敛 | `DP-10/13` | `#05,#06,#11,#66` | 幂等/交换/结合性质检验 + 5 副本分区混沌 2,000 编辑收敛 |
| [`#68`](../challenges/68-raft-kv/SPEC.md) | 确定性 Raft 共识与快照压缩 (`raft-kv`) | S7 | `L1+L2+L3+L5` | CP 线性一致共识（Figure 8 安全）、ReadIndex 与 §7 日志压实/`InstallSnapshot` | `DP-10/11` | `#20,#22,#24,#27,#47` | **Jepsen Maelstrom `lin-kv`** + 跨 3 代快照追赶 + 有界 WAL |
| [`#69`](../challenges/69-mini-dynamo/SPEC.md) | Mini-Dynamo 一致性哈希与法定人数 KV (`mini-dynamo`) | S7 | `L3+L4+L5` | 虚拟节点哈希环、可调 `N/R/W` 法定人数、向量时钟 Siblings、提示移交与 Merkle 反熵 | `DP-01/10/11/13` | `#23,#42,#47,#66` | 1 万键均衡 CV`<15%` + AP 分区 Siblings + `<5%` Merkle 修复 |
| [`#70`](../challenges/70-sharded-2pc/SPEC.md) | 分片 2PC 分布式事务引擎 (`sharded-2pc`) | S7 | `L3+L4+L5` | 跨分片两阶段提交、精准崩溃窗口存疑锁恢复与死锁预防（Wound-Wait） | `DP-10/11` | `#11,#24,#47,#54,#68,#69` | 3 分片 500 并发转账 + 代理精准 `PREPARE_OK` 强杀 + 总额守恒 |
| [`#71`](../challenges/71-bptree-store/SPEC.md) | 页式磁盘 B+Tree 与 LRU-K 缓冲池 (`bptree-store`) | S8 | `L1+L3` | 4KB 槽页二进制布局、有界 LRU-K 缓冲池驱逐与树分裂/合并平衡 | `DP-05/07/11/12` | `#12,#22,#24,#47` | 16 页极限缓存 5 万随机操作差分预言机 + 树不变量审计 |
| [`#72`](../challenges/72-lsm-store/SPEC.md) | 崩溃安全 LSM-Tree 引擎 (`lsm-store`) | S8 | `L1+L3(+L5)` | 大于内存不可变 SSTable、布隆过滤器、多路分层压实与原子 `MANIFEST` | `DP-01/06/11/12` | `#22,#23,#26,#27,#47` | 15 轮压缩期 `SIGKILL` + 零假阴性 Bloom + 空间放大门 |
| [`#73`](../challenges/73-bm25-search/SPEC.md) | 全文倒排索引与 BM25 检索 (`bm25-search`) | S8 | `L1+L2` | 压缩倒排跳表求交、词位短语邻近匹配与 BM25 堆式 Top-K 排序 | `DP-01/02/12/14` | `#02,#05,#06,#11,#26,#32,#34` | 1 万文档语料 + 布尔/短语/BM25 预言机（`1e-5` 容差） |
| [`#74`](../challenges/74-columnar-ts/SPEC.md) | 列式时序压缩分析引擎 (`columnar-ts`) | S8 | `L1` | Gorilla 浮点 XOR/RLE/字典位压缩、Zone-Map 块剪枝与向量化分组聚合 | `DP-05/06/12/14` | `#08,#09,#11,#22,#24,#26` | 50 万行位级无损往返 + 压缩率 `<=25%` + DuckDB 黄金集 |
| [`#75`](../challenges/75-minisql/SPEC.md) | 嵌入式关系型 MiniSQL 引擎 (`minisql`) | S8 | `L1+L3` | SQL 解析/计划优化、Hash/索引连接、子查询与三值 `NULL` 逻辑 | `DP-01/03/04/12/15` | `#05,#06,#08,#11,#19,#34,#71` | **SQLite `sqllogictest` (`.slt`)** + 2 万×2 万 Join 门 |
| [`#76`](../challenges/76-mvcc-aries/SPEC.md) | MVCC 并发事务与 ARIES WAL 恢复 (`mvcc-aries`) | S8 | `L1+L3+L4+L5` | 多版本非阻塞快照隔离、写-写冲突检测与跨主表/二级索引 Redo/Undo | `DP-09/11` | `#22,#47,#54,#71,#75` | Hermitage 隔离套件 + 主表/索引间确定性故障钩子 `SIGKILL` |
| [`#77`](../challenges/77-stream-window/SPEC.md) | 事件时间窗口流处理引擎 (`stream-window`) | S8 | `L1+L3(+L4/5)` | Event-Time 水位线触发、迟到数据分流、动态会话合并与检查点恢复 | `DP-06/10/11` | `#11,#20,#36,#47,#64` | 10 万乱序事件全跑 vs `SIGKILL` 续跑一致（`M_base+32MB`） |
| [`#78`](../challenges/78-git-pack/SPEC.md) | Git 兼容版本库与 Packfile v2 (`git-pack`) | S8 | `L1` | 内容寻址 Merkle DAG 提交图 LCA、Packfile `OFS_DELTA` 差分还原与互操作 | `DP-03/05/11/13/15` | `#23,#26,#27,#31,#35,#41,#42,#55` | 外部真实 **`git fsck --strict`** 与 `git gc` 双向交叉验真 |
| [`#79`](../challenges/79-artifact-reg/SPEC.md) | 内容寻址制品库与镜像服务 (`artifact-reg`) | S8 | `L1+L3+L4+L5` | 跨请求分片续传上传、写入摘要原子校验与并发安全标记-清除在线 GC | `DP-07/09/11` | `#11,#23,#25,#27,#47,#52,#78` | 分片续传 + 摘要篡改拒收 + 上传/在线 GC 并发竞态压测 |
| [`#80`](../challenges/80-prop-graph/SPEC.md) | 持久化属性图与路径查询引擎 (`prop-graph`) | S8 | `L1+L3` | 磁盘邻接/标签/属性索引与递归多跳 Cypher 子集模式匹配（环剪枝） | `DP-01/03/12/13` | `#08,#11,#26,#34,#38,#71` | 10 万节点持久化图（5 万跳深链防爆栈）+ 模式/Dijkstra 预言机 |
| [`#81`](../challenges/81-pty-editor/SPEC.md) | PTY/ANSI 模态终端文本编辑器 (`pty-editor`) | S9 | `L1+L6` | Raw TTY/`SIGWINCH`、VT100 增量差分渲染与大文件 Piece Table / Rope | `DP-01/02/07/12/15` | `#02,#12,#18,#32,#35` | 真实 **PTY + `pyte` + DSR (`\x1b[6n`)** 同步网格/光标断言 |
| [`#82`](../challenges/82-svg-raster/SPEC.md) | 2D SVG 矢量光栅化引擎 (`svg-raster`) | S9 | `L1+L2` | 贝塞尔曲线展平、扫描线奇偶/非零环绕填充、抗锯齿与预乘 Alpha 合成 | `DP-12/14` | `#12,#17,#28` | W3C SVG 几何子集 + 自动化 PSNR `>=36dB` / SSIM `>=0.99` |
| [`#83`](../challenges/83-bvh-ray/SPEC.md) | SAH-BVH 确定性 3D 光线追踪器 (`bvh-ray`) | S9 | `L1+L2(+L5)` | 3D 反射/折射光学、SAH-BVH 空间加速树与密集浮点内存布局吞吐 | `DP-01/12/14` | `#11,#12,#20,#28` | 3 万面网格 + 320×240 康奈尔盒自动化 SSIM `>=0.98` / RMSE |
| [`#84`](../challenges/84-wav-fft/SPEC.md) | 音频合成与 Radix-2 FFT 分析器 (`wav-fft`) | S9 | `L1+L2` | 复数 Radix-2 FFT、双二阶 IIR 滤波器数值稳定与 RIFF/WAV 编解码 | `DP-01/05/14` | `#11,#12,#24,#28` | 第三方 `wave` + `numpy.fft` 预言机 + Parseval 能量守恒 |
| [`#85`](../challenges/85-reactive-sheet/SPEC.md) | 增量反应式电子表格引擎（*7GUIs Cells*） (`reactive-sheet`) | S9 | `L1` | 动态依赖图拓扑脏传播、Early Cutoff 早截断与实时环检测错误传播 | `DP-01/13` | `#08,#11,#34,#38` | 5 万单元格 + 40 层菱形防指数爆炸 + 1,000 增量变更 |
| [`#86`](../challenges/86-physics2d/SPEC.md) | 确定性 2D 刚体物理引擎 (`physics2d`) | S9 | `L1+L2` | 宽相空间哈希、SAT 分离轴碰撞流形与顺序脉冲多体堆叠数值稳定 | `DP-01/12/14` | `#06,#11,#82` | 跨实现物理不变量容差（10 层箱 600 步）+ 同二进制位级复现 |
| [`#87`](../challenges/87-rv32im-emu/SPEC.md) | RISC-V RV32IM CPU 模拟器 (`rv32im-emu`) | S9 | `L1` | 真实硬件 ISA 位精确解码、32 位补码/乘除边界、ELF 加载与指令解码热循环 | `DP-05/12/14` | `#12,#24` | 官方 **`riscv-tests`**（48 个 `rv32ui`/`rv32um`）+ 真实 C ELF |
| [`#88`](../challenges/88-elf64-audit/SPEC.md) | ELF64 二进制分析与安全审计 (`elf64-audit`) | S9 | `L1` | 复杂偏移图交叉解析（段/节/符号/重定位/动态表）与抗恶意畸形 Fuzz | `DP-04/05/06/08` | `#11,#12,#24,#87` | GNU `readelf` 差分 + 20 恶意 Fuzz ELF（`M_base+32MB`） |
| [`#89`](../challenges/89-shm-ringbuf/SPEC.md) | 跨进程共享文件映射环形缓冲 IPC (`shm-ringbuf`) | S9 | `L1+L3+L6` | 规范 64B 共享环头、跨环回绕防护与双模（`mmap-atomic`\|`file-lock`）C 互操作 | `DP-05/06/08/15` | `#12,#22,#24` | 双独立进程 50MB 变长校验流 + 参考 C 进程双模互操作验真 |
| [`#90`](../challenges/90-c-ffi-bridge/SPEC.md) | C ABI 外部函数与原生插件桥接器 (`c-ffi-bridge`) | S9 | `L6` | 双向 C ABI 结构体对齐编组、零泄漏生命周期与纯 `void* ctx` 回调 | `DP-07/15` | `#11,#12,#88` | **`libwypn_ffi_fixture.{so,dylib,dll}`** 12 契约 + `active_allocs==0` |
| [`#91`](../challenges/91-wasm1-vm/SPEC.md) | WebAssembly 1.0 核心虚拟机 (`wasm1-vm`) | S10 | `L1+L2` | 执行前多态栈静态验证、安全 Trap/Fuel 沙箱与 WASI 导入桥接 | `DP-03/05/12/14` | `#11,#12,#24,#26,#87` | 官方 **W3C Wasm Spec Testsuite**（`.wast`→JSON 数千断言） |
| [`#92`](../challenges/92-miniml-tc/SPEC.md) | Hindley-Milner + ADT 静态类型检查器 (`miniml-tc`) | S10 | `L1` | 多态合一（Occurs Check）、Let-多态泛化、ADT 模式穷尽性证明与源码诊断 | `DP-01/03/04/13` | `#11,#12,#19,#34,#38` | 300 例 `MiniML` 主类型/跨度/穷尽性 + 5,000 行近线性测 |
| [`#93`](../challenges/93-miniml-wasm/SPEC.md) | `MiniML`→Wasm 优化编译器与 GC (`miniml-wasm`) | S10 | `L1` | 闭包转换、ANF/SSA、TCO/DCE 优化与 4MB Wasm 线性内存堆分配/标记清除 GC | `DP-03/12/15` | `#12,#26,#91,#92` | **`wasm-validate`** + `wasmtime`/`#91` 双验 + 4MB 堆 10 万对象回收 |
| [`#94`](../challenges/94-cst-fmtlint/SPEC.md) | 无损 CST 源码格式化与 Linter (`cst-fmtlint`) | S10 | `L1` | 注释/空白全保真无损 CST、静态规则引擎与偏移安全 `--fix` 自动重构 | `DP-04/13/15` | `#11,#12,#19,#35,#37,#92` | 100 棘手注释文件：AST 等价 + 零丢注释 + 幂等 + `--fix` 清零 |
| [`#95`](../challenges/95-lsp-server/SPEC.md) | LSP 3.17 语言服务器 (`lsp-server`) | S10 | `L0+L1+L5` | UTF-8↔UTF-16 坐标映射、增量区间 `didChange`、残缺 AST 恢复与 `$/cancelRequest` | `DP-02/04/08/09/13` | `#02,#50,#85,#92,#94` | **LSP 3.17** 剧本客户端（Emoji UTF-16/残缺补全/跨文件/取消） |
| [`#96`](../challenges/96-pubgrub-pkg/SPEC.md) | PubGrub CDCL 求解包管理器 (`pubgrub-pkg`) | S10 | `L1+L4` | CDCL 冲突学习版本求解、SemVer 代数、可读冲突归因与加密锁文件安装 | `DP-01/04/13` | `#11,#12,#13,#23,#25,#27,#38,#53,#79` | **PubGrub** 病态回溯冲突集 + 对接 `#79` 制品库防篡改安装 |
| [`#97`](../challenges/97-hermetic-build/SPEC.md) | 内容寻址密封增量构建系统 (`hermetic-build`) | S10 | `L1+L3+L4+L5` | 密封输入沙箱、输出哈希 Early Cutoff、并发 DAG Chrome Trace 与远程缓存 | `DP-07/09/13/15` | `#11,#13,#23,#38,#43,#45,#53,#61,#79` | 40 目标构建：早截断 0 重跑 + 偷读拦截 + `#79` 远程 100% 命中 |
| [`#98`](../challenges/98-auth-gateway/SPEC.md) | 零信任认证授权 API 网关 (`auth-gateway`) | S10 | `L2+L4+L5` | **`Ed25519 (RFC 8032)`** + `HS256` JWT、TOTP/PKCE 与 RBAC/ABAC 策略引擎 | `DP-02/04/05/09` | `#07,#11,#13,#20,#21,#23,#29,#56,#58,#62` | **RFC 8032/6238/7519** 向量 + 9 类 CVE（含 `EdDSA→HS256` 混淆） |
| [`#99`](../challenges/99-obs-telemetry/SPEC.md) | 云原生可观测性遥测聚合引擎 (`obs-telemetry`) | S10 | `L1+L2+L3+L4+L5` | OpenMetrics 抗复位速率/分位数、W3C `traceparent` 追踪树与虚拟时钟告警 | `DP-06/09/12/13/14` | `#09,#11,#20,#32,#34,#52,#53,#74` | Counter Reset/高基数（`M_base+48MB`）+ 1k 乱序 Span + 虚拟时钟 |
| [`#100`](../challenges/100-plforge/SPEC.md) | **PlForge 生产级多服务大考** (`plforge`) | S10 | `L0–L5` | 16+ 自建模块生态集成、混沌强杀高可用、可配置浸泡零泄漏与优雅停机 | `DP-07/09/11/12/15` | `#11,#12,#20,#52,#53,#55,#56,#58,#62,#63,#67,#73,#75,#76,#91,#98,#99` | 5 维混沌浸泡夹具（E2E/Wasm 沙箱/`SIGKILL`/Trace/RSS 斜率`<10%`） |

---

## 5. 标准库累计复用主干与 DAG

```mermaid
flowchart TD
    S1["Stage 1 (#01-#10): coreio / utf8x / ringbuf / mapx / sortx / pathurl / csvx / numx / tapx"]
    S2["Stage 2 (#11-#20): jsonx / clispec / tomlx / jsonpatch / jsonschema / mustachex / xmlx / unicodex / diagx / logx"]
    S3["Stage 3 (#21-#30): binx / crcx / cryptox / cborx / tarx / bitpackx / deflatex / pngx / bigintx / aeadx"]
    S4["Stage 4 (#31-#40): globx / regexx / mdownx / jpathx / diffx / chronox / prettyx / graphx / pegx / triex"]
    S5["Stage 5 (#41-#50): Walk / Merkle / MiniBuild / Shell / ProcSup / Backup / WAL-KV / TAP-Bench / FastCDC / JSON-RPC"]
    S6["Stage 6 (#51-#60): DNS / HTTP1 / RESP / WebSocket / Proxy / RUDP / X25519-Noise / MQTT / BitTorrent"]
    S7["Stage 7 (#61-#70): Crawler / Limit-CB / JobQ / Mini-Kafka / Supervise / SWIM / CRDT / Raft+Snap / Mini-Dynamo / 2PC"]
    S8["Stage 8 (#71-#80): B+Tree / LSM / BM25 / Columnar / MiniSQL / MVCC-ARIES / Stream / Git-Pack / CAS-Reg / Graph"]
    S9["Stage 9 (#81-#90): PTY-Editor / SVG / Raytracer / WAV+FFT / Spreadsheet / Physics / RV32IM / ELF64 / IPC / C-FFI"]
    S10["Stage 10 (#91-#100): Wasm1-VM / MiniML-TC / MiniML-Wasm+GC / CST-Lint / LSP / PubGrub / Hermetic / Ed25519-GW / Obs / PlForge"]

    S1 --> S2 & S3 & S4
    S2 --> S4 & S5 & S6 & S10
    S3 --> S4 & S5 & S6 & S8 & S9
    S4 --> S5 & S8 & S9 & S10
    S5 --> S6 & S7 & S8 & S9 & S10
    S6 --> S7 & S10
    S7 --> S8 & S10
    S8 --> S10
    S9 --> S10
```

五大跨阶段核心复用主干：
1. **现代密码与安全链**：`#21 Base` + `#23 SHA-256/HKDF` + `#29 BigInt` + `#30 ChaCha20-Poly1305` → `#58 X25519/Noise_XX` → `#98 Ed25519 零信任网关`
2. **存储引擎与数据库链**：`#22 CRC` + `#26 BitPack/LEB128` + `#47 Bitcask WAL` → `#71 B+Tree` & `#72 LSM-Tree` → `#75 MiniSQL` → `#76 MVCC+ARIES`
3. **分布式 CP/AP 正交双链**：`#66 SWIM Gossip` → `#67 Delta-CRDT` & `#69 Mini-Dynamo（AP 法定人数）`；`#68 Raft+Snapshot（CP 共识）` + `#69` → `#70 分片 2PC`
4. **软件供应链闭环**：`#38 Tarjan SCC` + `#42 Merkle` + `#43/#45 进程构建` → `#78 Git Packfile` → `#79 制品库` → `#96 PubGrub` & `#97 密封构建`
5. **非自举语言工具链**：`#19 源码跨度诊断` + `#37 Wadler-Lindig` + `#50 JSON-RPC IPC` + `#91 Wasm 1.0 VM` → `#92 MiniML 类型检查` → `#93 MiniML→Wasm+GC` → `#94 无损 CST` → `#95 LSP 3.17`

---

## 6. 15 类设计压力速查索引（按缺陷定位题目）

| 压力编号 | 压力维度 | 覆盖的代表挑战 |
| :-: | :--- | :--- |
| **DP-01** | 隐性 $O(n^2)$ / 指数回溯 | `#01`, `#05`, `#06`, `#08`, `#31`, `#32`, `#33`, `#35`, `#37`, `#39`, `#40`, `#73`, `#75`, `#85`, `#96` |
| **DP-02** | UTF-8 文本与原始字节边界 | `#02`, `#07`, `#11`, `#17`, `#18`, `#19`, `#21`, `#25`, `#54`, `#55`, `#81`, `#95` |
| **DP-03** | 深递归与调用栈耗尽 | `#01`, `#11`, `#15`, `#16`, `#17`, `#32`, `#33`, `#34`, `#37`, `#39`, `#51`, `#75`, `#80`, `#91`, `#92`, `#93` |
| **DP-04** | 错误传播与源码诊断工学 | `#03`, `#07`, `#10`, `#12`, `#13`, `#14`, `#15`, `#16`, `#19`, `#34`, `#39`, `#43`, `#75`, `#92`, `#94`, `#95`, `#96` |
| **DP-05** | 定长位运算、字节序与溢出 | `#20`–`#30`, `#36`, `#49`, `#51`, `#58`, `#71`, `#74`, `#78`, `#84`, `#87`, `#88`, `#89`, `#91`, `#98` |
| **DP-06** | 流式处理与常数内存天花板 | `#01`, `#02`, `#04`, `#08`, `#17`, `#22`, `#23`, `#27`, `#42`, `#46`, `#49`, `#53`, `#56`, `#64`, `#72`, `#74`, `#77`, `#88`, `#99` |
| **DP-07** | 资源生命周期与 FD/进程泄漏 | `#04`, `#20`, `#41`, `#43`, `#44`, `#45`, `#47`, `#48`, `#50`, `#52`, `#53`, `#56`, `#60`, `#61`, `#65`, `#79`, `#90`, `#97`, `#100` |
| **DP-08** | 部分读、短写与任意线帧切分 | `#24`, `#26`, `#44`, `#50`, `#51`, `#52`, `#53`, `#54`, `#55`, `#57`, `#58`, `#59`, `#88`, `#89`, `#95` |
| **DP-09** | 并发公平性、取消传播与背压 | `#45`, `#52`, `#54`, `#55`, `#56`, `#57`, `#59`, `#60`–`#66`, `#76`, `#79`, `#95`, `#97`, `#98`, `#99`, `#100` |
| **DP-10** | 确定性故障注入与分布式分区 | `#57`, `#60`, `#62`, `#63`, `#66`, `#67`, `#68`, `#69`, `#70`, `#77` |
| **DP-11** | 崩溃安全、原子落盘与撕裂写 | `#42`, `#46`, `#47`, `#54`, `#59`, `#63`, `#64`, `#68`, `#69`, `#70`, `#71`, `#72`, `#76`, `#77`, `#78`, `#79`, `#100` |
| **DP-12** | 内存布局、高频分配与尾延迟 | `#05`, `#26`, `#27`, `#28`, `#35`, `#40`, `#47`, `#49`, `#64`, `#71`–`#75`, `#80`–`#83`, `#86`, `#87`, `#91`, `#93`, `#99`, `#100` |
| **DP-13** | 共享图、循环引用与增量重算 | `#13`, `#14`, `#15`, `#32`, `#38`, `#39`, `#40`, `#41`, `#43`, `#61`, `#65`, `#67`, `#69`, `#78`, `#80`, `#85`, `#92`, `#96`, `#97` |
| **DP-14** | 数值吞吐、浮点确定性与精度 | `#09`, `#11`, `#29`, `#30`, `#34`, `#36`, `#48`, `#58`, `#73`, `#74`, `#82`, `#83`, `#84`, `#86`, `#91`, `#99` |
| **DP-15** | 多模块治理与原生 ABI/FFI | `#10`, `#43`, `#46`, `#48`, `#50`, `#78`, `#81`, `#89`, `#90`, `#93`, `#94`, `#97`, `#100` |
