# What Your PL Needs — 架构规范与黑盒验证契约（ARCHITECTURE）

> 本文档定义 *What Your PL Needs* 100 项通用编程语言完备性验证挑战的核心架构：宿主原语分级指南（`L0–L6`）、十阶段演进模型、15 类刻意设计压力（`DP-01..DP-15`）、范式无关规范法则、以及 `wypn` 两道门禁黑盒测试契约。

---

## 1. 核心设计哲学与君子自检定位

### 1.1 双指标驱动的全局不变量

体系通过两项互补指标刻画一门通用编程语言（General-Purpose PL）的真实工程成熟度：

- **`Passed`（总通过数，0–100）**：已通过黑盒两道门禁验收的挑战总数，反映语言的**横向能力广度**（允许跳过局部短板先验证优势方向）。
- **`Progress`（连续推进度，0–100）**：从 `#01` 起**无间断连续通过**的最大题号 $k$（即 `#01..#k` 全部通过），反映语言的**纵向工程成熟度与标准库基座完整度**。

这两项指标对 `#01–#100` 的排布施加了三条硬性架构不变量：

1. **宿主能力单调解锁（Host Capability Monotonicity）**：所需宿主/OS 原语沿 `L0 → L6` 单调递增，避免在前期挑战中提前索要后期原语，确保 `Progress` 曲线平滑反映真实成长。
2. **标准库有机生长（Organic Stdlib Accretion）**：挑战 `#N` 鼓励直接复用本语言在 `#01..#(N-1)` 阶段产出的可复用模块；前置基础件严格排在依赖它的系统之前，形成**无环依赖 DAG**（`dep < id`）。
3. **单一能力跃迁（Distinct Capability Breakthrough）**：每个编号 `#N` 必须验证至少一项此前未充分验证的**本质新能力**或**新设计压力**，不靠堆砌代码量（LOC Padding）或同质换皮凑数。

### 1.2 君子协定原则（Honor System — 无反作弊监控）

*What Your PL Needs* 的唯一服务对象是**编程语言设计者与实现者本人**——它是一张帮你定位语言短板、引导标准库建设顺序的工程体检表，而不是一场面向陌生人的防作弊竞赛。

因此，本体系明确坚持：
- **零反作弊监控（No Anti-Cheat Policing）**：评测器 `wypn` 不剥离环境变量 `PATH`，不扫描 PE/ELF/Mach-O 动态导入表，不维护宿主模块黑名单，也不划分信任等级或设置“作弊封禁”门禁。
- **清晰的君子边界指南（Honor-System Design Guideline）**：§3 给出的 `L0–L6` 宿主原语表与“核心逻辑用被测 PL 自研”准则写在规范与每题 `SPEC.md` 中，供作者自我对齐。调用宿主现成 `json`/`zlib`/`sqlite3`/`http.server` 虽然能骗过黑盒测试，但唯一受损的是作者自己——你将错失暴露语言真实缺陷的宝贵机会。

---

## 2. 宿主最小原语与现代 PL 标准库分层参考

本体系的 `L0–L6` 分层与黑盒设计吸收了以下六大现代运行时与语言标准库的工程实践：

| 参考体系 | 关键分层机制 | 对本架构的直接启示 |
| :--- | :--- | :--- |
| **WASI Preview 1 → Preview 2 (0.2)** | 从单一类 POSIX 扁平表演进为基于 Component Model + WIT 的**能力模块化接口**（`wasi:io`, `wasi:cli`, `wasi:clocks`, `wasi:random`, `wasi:filesystem`, `wasi:sockets`），显式拆分 `wall-clock` 与 `monotonic-clock`、`random` (CSPRNG) 与 `insecure-seed`。 | 宿主原语按能力域正交分层；时钟明确区分墙钟与单调时钟；随机原语仅提供原始熵源而非上层密码算法。 |
| **最小 POSIX 系统调用基线** | 极简流（`read`/`write`/`_exit`）→ 文件（`open`/`close`/`stat`/`readdir`/`fsync`）→ 进程与管道（`fork`/`execve`/`pipe`/`waitpid`/`setpgid`）→ 网络（`socket` 族）→ 多路复用（`poll`/`epoll`/`kqueue`）→ 终端与原生边界（`termios`/PTY、`mmap`、`dlopen`）。 | 仅凭约 30 个跨平台等价原语（POSIX / Win32 / WASI）即可支撑全栈工程软件，无需绑定任何特定 OS。 |
| **Zig 标准库分层** | `std.mem.Allocator` → `std.posix` → `std.fs`/`std.net` → 非泛型侵入式带缓冲 `std.Io.Reader`/`Writer`（缓冲置于 vtable 之上消除热路径虚调用）→ 高层编解码。 | 缓冲 I/O 抽象与显式资源生命周期是跨越 Stage 1→3 与 Stage 5→6 性能断崖的核心基石。 |
| **Hare 标准库分层** | `rt`（引导与原始 syscall）→ `os`/`net` → `io::handle`（统一内核 `io::file` 与用户态 `io::stream`）→ `bufio`/`fmt`/`crypto`。 | 极小原语面通过统一字节流抽象即可无缝拼接文件、管道、Socket、哈希与压缩流。 |
| **Roc 平台/宿主架构（Platform & Host）** | 语言核心完全纯函数、标准库零 I/O 原语；OS 交互由外置 Host 通过 Platform 暴露为带类型区分的效应接口（`->` vs `=>`）。 | 纯函数式/效应型语言即使没有内置 syscall，只要其 Host 仅封装 `L0–L6` 原语而不代劳领域逻辑，即可自然完成全部 100 题。 |
| **Gleam 与 Janet 的宿主边界** | **Gleam**：极简跨目标 `gleam_stdlib` + 薄 `@external` FFI 桥接 BEAM/JS；**Janet**：极小 C 核心 + 原生 Fiber + 显式区分阻塞层（`os`/`file`）与非阻塞事件循环层（`ev`/`net`）+ `ffi/`。 | 并发原语必须对事件循环、OS 线程、绿色线程/Actor 三种模型一视同仁；托管语言应在君子协定下区分“宿主调度原语”与“宿主业务大电池库”。 |

---

## 3. 宿主原语边界指南（L0–L6 君子协定）

### 3.1 宿主原语七级单调解锁表（L0–L6）

以下七个层级清晰界定了**每个阶段建议向 OS / 宿主运行时请求的最小原始能力**，帮助作者循序渐进地建设语言的运行时接口，而无需在早期就构建庞大的系统绑定层：

| 层级 | 名称与首次解锁点 | 建议的最小抽象原语 | POSIX / Linux 等价 | Windows NT / Win32 等价 | WASI 0.2 / 宿主运行时等价 | 建议自研而非借用宿主库的范围 |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **L0** | **最小计算与标准字节流**<br>（Stage 1，`#01` 起） | 读 `stdin` 原始字节、写 `stdout`/`stderr` 原始字节、退出码 `exit(code)`、动态内存分配（GC/堆/线性内存增长）、基础整数/位运算与 IEEE-754 浮点基础运算 | `read(0)`, `write(1/2)`, `_exit`, `brk`/`mmap(ANON)` | `GetStdHandle`, `ReadFile`, `WriteFile`, `ExitProcess`, `VirtualAlloc` | `wasi:cli/stdin,stdout,stderr,exit`; `wasi:io/streams`; 宿主堆与标准流 | 正则、文本格式解析库、编码库 |
| **L1** | **命令行环境与本地文件系统**<br>（Stage 1，`#03` 起） | 读取 `argv` 与环境变量 `env`、当前目录 `cwd`、文件 `open`/`read`/`write`/`seek`/`ftruncate`/`close`、元数据 `stat`/`lstat`、目录遍历 `readdir`、`mkdir`/`rmdir`/`unlink`、**同文件系统原子重命名 `rename`**、符号链接读写 | `open`/`openat`, `read`, `write`, `lseek`, `ftruncate`, `close`, `stat`/`lstat`, `getdents`, `mkdir`, `rmdir`, `unlink`, `rename`, `readlink`/`symlink`, `getcwd` | `GetCommandLineW`, `GetEnvironmentStringsW`, `CreateFileW`, `SetFilePointerEx`, `SetEndOfFile`, `GetFileAttributesExW`, `FindFirstFileW/Next`, `MoveFileExW` | `wasi:cli/environment`; `wasi:filesystem/preopens,types` | Glob/gitignore 库、归档解包库、MIME 探测库 |
| **L2** | **时钟、休眠、熵源与初等数学**<br>（Stage 2 末，`#20` 起） | **墙钟 UTC 时间**（秒+纳秒）、**单调递增时钟**、休眠 `sleep`、**OS CSPRNG 原始随机字节**；最小 `libm` 初等超越函数（`sin/cos/atan2/exp/log/pow/sqrt`——统一归属 **L2**） | `clock_gettime(REALTIME / MONOTONIC)`, `nanosleep`, `getrandom` / `/dev/urandom`, `libm` 基础函数 | `GetSystemTimePreciseAsFileTime`, `QueryPerformanceCounter`, `Sleep`, `BCryptGenRandom` | `wasi:clocks/wall-clock,monotonic-clock`; `wasi:random/random,insecure-seed`; 宿主 `libm` | 哈希/加密/HMAC/TLS/Ed25519 库、ISO-8601/Cron 解析库、完整 IANA 时区逻辑库、FFT/线性代数库 |
| **L3** | **子进程、管道、进程组与持久化刷盘**<br>（Stage 5，`#41` 起） | 子进程派生与执行（带 `argv`/`env`/`cwd` 及 stdio 重定向）、匿名管道 `pipe`、**单子进程双管道（`stdout`+`stderr`）就绪轮询或并发捕获**（防 64KB 管道死锁，支撑 `#45`）、等待子进程退出、**进程组派生与整组信号终止**（清理孙进程）、信号处理（`SIGINT`/`SIGTERM`/`SIGPIPE`）、**持久化刷盘 `fsync`/`fdatasync`**、建议性文件锁（`flock`）；可选 FS 事件监听（允许用 `stat` 轮询替代） | `fork`+`execve` / `posix_spawn`, `pipe`, `dup2`, `poll`/`select`（单子进程双管道）, `setpgid`, `kill(-pgid)`, `waitpid`, `sigaction`, `fsync`/`fdatasync`, `flock` | `CreateProcessW`, `CreatePipe`, 重叠/并发双管道读取, `CreateJobObject`/`AssignProcessToJobObject`/`TerminateJobObject`, `WaitForSingleObject`, `GetExitCodeProcess`, `SetConsoleCtrlHandler`, `FlushFileBuffers`, `LockFileEx` | 宿主子进程/双管道并发捕获/进程组终止原语 + `filesystem::sync-data` | Shell 命令解析器（在 `#44` 中不调用 `/bin/sh -c`）、SQLite/RocksDB/LMDB、Make 构建库 |
| **L4** | **原始传输层 Socket（TCP/UDP/Unix）**<br>（Stage 6，`#51` 起） | 创建/绑定/监听/接受/连接 TCP Socket、收发 UDP 数据报、**半关闭 `shutdown(SHUT_WR)`**、Socket 选项（`SO_REUSEADDR`, `TCP_NODELAY`, 收发超时、`O_NONBLOCK`）、获取本端/对端地址、Unix Domain Socket（或 Windows 命名管道） | `socket`, `bind`, `listen`, `accept`, `connect`, `send`/`recv`, `sendto`/`recvfrom`, `shutdown`, `setsockopt`, `getsockname` | Winsock2 (`WSAStartup`, `socket`, `bind`, `listen`, `accept`, `connect`, `send`/`recv`, `sendto`/`recvfrom`, `shutdown`, `setsockopt`) | `wasi:sockets/tcp,udp,network`; 宿主原始 TCP/UDP Socket | **`#51` DNS 挑战应直接构造 RFC 1035 UDP/TCP 报文而非调用 `getaddrinfo`**；全阶段自研 HTTP/WS/TLS/MQTT 线协议 |
| **L5** | **并发调度、I/O 多路复用与高精度定时器**<br>（Stage 6 `#52` 基础多连接解锁；Stage 7 `#61–#70` 全面展开） | **范式无关的三选一（或组合）并发基元**：① 非阻塞 I/O 多路复用（`poll`/`epoll`/`kqueue`/`IOCP`/`wasi:io/poll`）；② OS 线程 + 底层同步原语（原子 CAS、互斥锁、条件变量/futex）；③ 语言原生绿色线程/Fiber/Actor/CSP 通道/STM + 定时器唤醒 | `poll`/`epoll`/`kqueue`/`io_uring`, `pthread_*`, C11 atomics, `futex`, `timerfd` | `IOCP`/`WSAPoll`, `CreateThread`, `SRWLOCK`/`WakeByAddress`, `CreateWaitableTimer` | `wasi:io/poll`; BEAM 进程/邮箱; Go goroutine/chan; Janet `ev`; GHC 线程/MVar/STM | 第三方消息队列（Kafka/RabbitMQ）、分布式一致性库（etcd/Raft）、现成限流熔断框架 |
| **L6** | **原生系统边界：原始 TTY/PTY、内存映射与 C ABI / FFI**<br>（Stage 9，`#81` 起） | ① `isatty`、窗口尺寸与 `SIGWINCH`、**Raw Mode 原始终端**；② 文件/匿名内存映射 `mmap`/`munmap`/`msync` 与共享内存 IPC（`#89` 同时支持文件锁双模）；③ 动态库加载（`dlopen`/`dlsym`）及按平台 C ABI 调用扁平 C 函数与回调 | `isatty`, `ioctl(TIOCGWINSZ)`, `tcgetattr`/`tcsetattr`, `mmap`/`munmap`/`msync`, `shm_open`, `dlopen`/`dlsym`/`dlclose` | `_isatty`, `GetConsoleScreenBufferInfo`, `SetConsoleMode(ENABLE_VIRTUAL_TERMINAL_*)`, `CreateFileMappingW`/`MapViewOfFile`, `LoadLibraryW`/`GetProcAddress` | 宿主原生 FFI 适配器（如 BEAM NIF/Port、JS N-API、Roc Host ABI、WASI Component ABI） | `ncurses`/`termbox`/`libpng`/`SDL`/`Cairo`/`FFmpeg`/`libgit2`/`tree-sitter` |

> **不强制 JIT / 可执行内存（`mprotect(PROT_EXEC)`）**：Stage 10 的虚拟机与编译器可通过字节码/树遍历解释器或编译至标准 `.wasm` 目标全部通过，不强制申请 `W^X` 可执行页。

---

### 3.2 核心逻辑自包含原则与托管语言净室指南

- **自包含准则（Core Logic Self-Containment）**：决定挑战 `#N` 核心算法、数据结构、词法/语法解析、编解码、协议状态机或存储布局的代码，应使用被测编程语言自身编写；一旦通过 `#N`，你在 `#N` 产出的模块即成为你语言的合法标准库，可供 `#(N+1)..#100` 无限制复用。
- **区分语言内建原语与大电池库**：
  - **语言内建原语（鼓励直接使用）**：数值、布尔、字节/字符串切片、内建集合（`dict`/`table`/`slice`/`Map`）、闭包、代数数据类型/结构体、Result/异常、原生并发原语及 `L0–L6` 宿主薄封装。
  - **大电池领域模块（净室自测时应避免借用）**：即使宿主或语言现有生态已有 `json`/`re`/`zlib`/`sqlite3`/`http.server`/`:crypto`，自测 `#N` 时亲手在目标 PL 中实现核心逻辑，才能真正检验该语言的表达力与运行时表现。

---

### 3.3 12 项高争议边缘案例设计指南

| 边缘领域 | 推荐做法（自研边界内） | 应避免直接借用 | 理由说明 |
| :--- | :--- | :--- | :--- |
| **1. 正则表达式** | 通过 `#32` 后复用自己实现的 NFA/PikeVM 正则引擎 | PCRE2 / RE2 / 宿主 `RegExp` / `re` | 正则自动机与防 ReDoS 是 Stage 4 关键能力跃迁。 |
| **2. 密码学** | 从 **L2** 获取原始 CSPRNG 熵字节；算法用目标 PL 位运算实现 | OpenSSL / libsodium / `:crypto` / WebCrypto 计算 SHA-256/512、HMAC、HKDF、ChaCha20-Poly1305、X25519、Ed25519 | 现代密码原语精炼且有确定性 NIST/RFC/Wycheproof 向量，能深度检验位运算与常数时间编码。 |
| **3. 压缩** | 复用 `#26`/`#27` 自研位流、Huffman、Deflate/Gzip/Zlib | `zlib` / `libdeflate` / `zstd` / `node:zlib` | 位流与滑动窗口是二进制处理能力的核心分水岭。 |
| **4. 嵌入式数据库** | 基于 `L1+L3` 原始文件、`fsync`、`rename`（及可选 `mmap`）自研 | `libsqlite3` / RocksDB / LMDB / DuckDB | 存储布局与崩溃恢复是 Stage 5 & 8 的核心检验点。 |
| **5. 加密传输（Noise/TLS）** | `#58` 基于 L4 TCP + 复用 `#23/#29/#30` 实现 X25519 + Noise_XX 握手/Rekeying | OpenSSL / rustls / mbedTLS | 避免 X.509 ASN.1 历史包袱，同时完整检验前向保密握手与帧认证。 |
| **6. 网络线协议** | 基于 L4 原始 TCP/UDP 自研线协议（非 `#51` 场景可用 `getaddrinfo` 或自研 `#51`） | `libcurl` / `net/http` / `hyper` / `aiohttp`；`#51` 避免调用 `getaddrinfo` | 充分暴露部分读、粘包、流控与半关闭处理能力。 |
| **7. 大整数（BigInt）** | 常规题使用语言内建整数（定宽或原生 BigInt 均可）；`#29` 净室实现多 Limb 算术/GCD/模幂 | GMP / OpenSSL BN；在 `#29` 中避免调用宿主 `math.gcd`、`fractions` 及三参 `pow(a,e,m)`/`:crypto.mod_pow` | 既不惩罚原生 BigInt 语言，也保证 `#29` 真正验证大数模幂能力，为 `#30`/`#58`/`#98` 铺路。 |
| **8. Unicode / 时区静态码表** | **允许嵌入官方只读标准数据表**（Unicode UCD、IANA TZif），算法与查表结构由目标 PL 实现 | `libicu` / `Intl.Segmenter` / OS 区域化 API | 标准码表是静态数据而非外部算法库，分离数据与算法既公平又务实。 |
| **9. 浮点初等数学（`libm`）** | 允许使用硬件浮点及 `L2` 最小 `libm` 初等函数（`sqrt`/`sin`/`cos`/`atan2`/`exp`/`log`/`pow`） | BLAS / LAPACK / FFTW / NumPy / 物理引擎库 | 初等函数属基础计算原语；FFT、光线求交、物理求解由目标 PL 实现。 |
| **10. 基础内存集合** | 常规题可使用语言内建集合；**专攻索引/结构的挑战**（如 `#05` 哈希防退化、`#71` B+Tree、`#72` LSM、`#81` Rope/Piece Table）应自研核心结构 | 外部 C++ STL / GLib 数据结构库 | 无内建 HashMap 的系统语言会在 Stage 1 亲手构建并在后续持续复用。 |
| **11. 图形、音频与 TUI** | 直接操作像素/PCM 数组与 L1 文件、L6 Raw TTY 输出 ANSI 转义序列 | `ncurses` / `libpng` / `SDL2` / `Cairo` / `FFmpeg` | 光栅化、DSP 与终端差量渲染本身就是 Stage 9 要验证的高强度能力。 |
| **12. 解析器生成与 VCS 库** | 手写词法器、递归下降 / Pratt / Packrat（或复用自己 `#39` 写出的元解析器） | `yacc` / `bison` / `ANTLR` / `tree-sitter` / `libgit2` | 词法语法分析与错误恢复是检验语言表达力的黄金标尺。 |

---

## 4. 十阶段演进曲线（#01–#100）与标准库生长架构

### 4.1 十阶段成熟度里程碑总表

| 阶段 | ID 区间 | 阶段名称 | 解锁宿主层 | 沉淀的标准库 / 生态模块 | `Progress` 里程碑含义 |
| :-: | :-: | :--- | :-: | :--- | :--- |
| **S1** | `#01–#10` | **引导、UTF-8 文本与核心 CLI 基座** | `L0 → L1` | `coreio`, `utf8x`, `ringbuf`, `mapx`, `sortx`, `pathurl`, `csvx`, `numx`, `tapx` | **`Progress = 10`（最小可用 CLI/文本语言）**：脱离玩具阶段，具备流式文本处理、核心集合与自持断言库。 |
| **S2** | `#11–#20` | **结构化数据、流式 XML、诊断与时钟** | `L1 → L2 (#20 起)` | `fmt/json`, `cli/args`, `fmt/toml`, `fmt/schema`, `fmt/tmpl`, `fmt/xml`, `core/unicode_width`, `core/diag`, `obs/log` | **`Progress = 20`（实用数据处理与配置语言）**：胜任 JSON/TOML/XML 配置、多错误源码诊断与日常工程工具。 |
| **S3** | `#21–#30` | **二进制编解码、位打包、密码学、压缩与大数** | `L1–L2` | `enc/base`, `hash/crc`, `crypto/sha256_hkdf`, `enc/cbor`, `archive/tar`, `enc/bitpack_varint`, `compress/deflate`, `media/png`, `math/bigint`, `crypto/aead` | **`Progress = 30`（二进制与密码编解码完备语言）**：证明文本与原始字节严格分离、位流精确性与现代认证加密能力。 |
| **S4** | `#31–#40` | **自动机、文法分析、差异算法、时区与图算法** | `L1–L2` | `text/glob`, `text/regex`, `text/md`, `lang/pratt_jpath`, `text/diff`, `time/tzif_cron`, `lang/pretty`, `graph/dag_scc`, `lang/peg`, `text/aho_trie` | **`Progress = 35–40`（开发者工具与前端编译器就绪）**：具备构建复杂静态分析、正则、差分与语法前端的全部抽象。 |
| **S5** | `#41–#50` | **OS 自动化、进程编排、WAL 持久化与本地 IPC** | `L3` | `fs/walk_merkle`, `build/dag_local`, `os/shell_proc`, `store/wal_kv`, `test/runner_tap`, `sync/fastcdc`, `ipc/jsonrpc` | **`Progress = 50`（完整单机系统与构建语言）**：过半里程碑！能编排子进程组、实现崩溃安全落盘并打通流式分帧 IPC。 |
| **S6** | `#51–#60` | **网络编程与二进制/文本线协议栈** | `L4 → L5 (#52 起)` | `net/dns`, `net/http1`, `net/resp`, `net/ws`, `net/proxy`, `net/rudp`, `crypto/noise_xx`, `net/mqtt`, `net/bt` | **`Progress = 60`（生产级网络协议语言）**：突破单机边界，承受碎片化/恶意网络流量，具备自研现代网络协议栈能力。 |
| **S7** | `#61–#70` | **并发控制、弹性调度与 CP/AP 分布式一致性** | `L5` | `sync/pool_bp`, `resil/limit_cb`, `msg/jobq_broker`, `sync/supervise`, `dist/swim_crdt`, `dist/raft`, `dist/dynamo_quorum`, `dist/tx_2pc` | **`Progress = 70`（生产后端与分布式系统语言）**：完整覆盖 CP 共识（Raft）与 AP 法定人数（Mini-Dynamo），高并发零死锁/泄漏。 |
| **S8** | `#71–#80` | **存储引擎、全文检索与数据密集型系统** | `L1+L3+L5` | `db/btree_lsm`, `search/bm25`, `analytics/columnar`, `db/sql_mvcc`, `stream/watermark`, `vcs/git_pack`, `pkg/cas_registry`, `db/graph` | **`Progress = 80`（数据库级存储与数据密集语言）**：验证大规模数据内存局部性、磁盘页/日志布局、MVCC 事务与图检索。 |
| **S9** | `#81–#90` | **计算密集、媒体仿真、PTY 编辑器与原生边界** | `L6` | `tui/vt_editor`, `gfx/svg_ray`, `dsp/wav_fft`, `calc/spreadsheet`, `sim/physics2d`, `emu/rv32im`, `bin/elf64`, `ffi/shm_cabi` | **`Progress = 85–90`（全谱系通用系统/应用语言）**：涵盖图形、音频、终端交互、物理/CPU 仿真与跨语言 C ABI 互操作。 |
| **S10** | `#91–#100` | **语言工程、开发者工具链与多服务终考** | `L0–L6 全集成` | `vm/wasm1`, `lang/miniml_tc_cc`, `lang/cst_lint`, `ide/lsp317`, `pkg/pubgrub_hermetic`, `sec/auth_eddsa`, `obs/metrics_trace`, `app/plforge` | **`Progress = 100`（工程完备通用编程语言）**：在大规模多模块复用、完整元工具链与端到端混沌生产大考下全线通关。 |

### 4.2 标准库无环复用 DAG 与演进纪律

```mermaid
flowchart TD
    S1["Stage 1 (#01-#10): IO / UTF-8 / RingBuf / Map / Sort / Path-URL / CSV / TAP"]
    S2["Stage 2 (#11-#20): JSON / CLI / TOML / Patch / Schema / XML-Stream / Width / Diag / Log"]
    S3["Stage 3 (#21-#30): Base / CRC / SHA-HKDF / CBOR / Tar / BitPack-LEB128 / Deflate / PNG / BigInt / AEAD"]
    S4["Stage 4 (#31-#40): Glob / NFA-Regex / CommonMark / JSONPath / Diff / TZif / Pretty / SCC / PEG / Aho"]
    S5["Stage 5 (#41-#50): Walk / Merkle / MiniBuild / Shell / ProcSup / Backup / WAL-KV / TAP-Bench / FastCDC / JSON-RPC"]
    S6["Stage 6 (#51-#60): DNS / HTTP1 / RESP / WebSocket / Proxy / RUDP / X25519-Noise / MQTT / BitTorrent"]
    S7["Stage 7 (#61-#70): Crawler / Limit-CB / JobQ / Mini-Kafka / Supervise / SWIM / CRDT / Raft+Snap / Mini-Dynamo / 2PC"]
    S8["Stage 8 (#71-#80): B+Tree / LSM / BM25 / Columnar / MiniSQL / MVCC-ARIES / Stream / Git-Pack / CAS-Reg / Graph"]
    S9["Stage 9 (#81-#90): PTY-Editor / SVG / Raytracer / WAV+FFT / Spreadsheet / Physics / RV32IM / ELF64 / IPC / C-FFI"]
    S10["Stage 10 (#91-#100): Wasm1-VM / MiniML-TC / MiniML-Wasm+GC / CST-Lint / LSP / PubGrub / Hermetic / Ed25519-GW / Obs / PlForge"]

    S1 --> S2 & S3 & S4
    S2 --> S4 & S5 & S6 & S10
    S3 --> S5 & S6 & S8 & S9
    S4 --> S5 & S8 & S9 & S10
    S5 --> S6 & S7 & S8 & S9 & S10
    S6 --> S7 & S10
    S7 --> S8 & S10
    S8 --> S10
    S9 --> S10
```

- **严格无环复用**：`#N` 只能依赖 `#01..#(N-1)` 沉淀的模块，严禁逆向依赖。
- **鼓励回归演进**：当后期挑战（如 `#55` 或 `#72`）暴露早期模块（如 `#05` 或 `#11`）的 API 或性能瓶颈时，鼓励重构旧模块并用 `wypn run --only 1-N` 做全量回归——这正是真实标准库演进的缩影。

---

## 5. 15 类刻意设计压力分类体系（DP-01 – DP-15）

| 压力编号 | 压力名称 | 试图暴露的 PL / 运行时缺陷 | 黑盒对抗触发机制 | 首次打击 → 升级路径 |
| :-: | :--- | :--- | :--- | :--- |
| **DP-01** | **隐藏 $O(n^2)$ 与复杂度陷阱** | 循环字符串二次复制、弱哈希退化、回溯正则 ReDoS | $N \to 10N$ 耗时扩展比门禁；`(a+)+$`/`a?^30 a^30` 病态串；高碰撞键 | `#01/#05–#08` → `#31/#32/#35/#40` → `#73/#75` |
| **DP-02** | **UTF-8 文本与原始字节边界** | 混用文本/字节、`\x00` 截断、UTF-16 偏移错算、宽字符错位 | `\x00`、孤立延续字节、4 字节 Emoji、CJK 双宽、混合 CRLF/LF 向量 | `#02–#04` → `#17/#18` → `#21–#28` → `#81` → `#95` |
| **DP-03** | **深递归与调用栈耗尽** | 缺 TCO、固定小栈溢出、手写显式栈语法笨拙 | 10k+ 层嵌套 JSON/XML/表达式、20k–50k 链式图与超深目录 | `#01/#11/#15/#17` → `#33/#34/#38` → `#80` → `#91–#93` |
| **DP-04** | **错误传播与源码诊断工学** | 错误吞噬、跨层丢上下文与行/列 Span、多错误聚合难 | 畸形配置、多处语法错误聚合、半损坏文件校验 stderr 与非零退出码 | `#03/#11–#19` → `#34` → `#92–#95` |
| **DP-05** | **定长位运算、字节序与溢出** | `f64` 精度截断、无符号右移缺失、有符号溢出 UB | SHA-256 回绕加、`#26` BitPack/LEB128、`#29` BigInt、`#30` AEAD、`#87` RV32IM、`#98` Ed25519 | `#21–#26` → `#27–#30` → `#58` → `#87` → `#91/#98` |
| **DP-06** | **流式处理与常数内存天花板** | 全量 `read_all`、惰性 thunk 空间泄漏、无流抽象 | 50–256 MB 连续流，强制 `PeakRSS <= M_base + M_working` | `#01/#04/#08` → `#17` → `#25–#28` → `#53/#56` → `#72/#74/#77` |
| **DP-07** | **资源生命周期与 FD/进程泄漏** | 依赖 GC 终结器关 FD 致 `EMFILE`、僵尸/孤儿孙进程、`SIGPIPE` | 低 `ulimit -n` 开关数百文件、`#45` 双管道死锁与孙进程组清理、客户端断连 | `#04` → `#41/#44/#45` → `#52–#56` → `#61–#65/#100` |
| **DP-08** | **部分读、短写与任意线帧切分** | 假定一次 `recv` 等于一条完整消息、忽视 `SHUT_WR` 半关闭 | 1 字节逐字节滴灌、多消息粘包、半关闭 EOF 等待完整响应 | `#24/#50` → `#52–#56` → `#57–#64` |
| **DP-09** | **并发公平性、取消传播与背压** | GIL 阻塞 I/O、无界队列 OOM、Slowloris 拖垮快客户端、孤儿任务 | 高并发混入慢读/慢写客户端、严格超时取消、尾延迟隔离验证 | `#45` → `#52–#56` → `#61–#65/#100` |
| **DP-10** | **确定性故障注入与分布式分区** | 依赖墙钟做租约/选举、乱序重放引发脑裂 | 固定种子代理注入丢包、重复、乱序、分区与重启，校验线性一致与收敛 | `#57` → `#66–#70`（SWIM/CRDT/Raft/Mini-Dynamo/2PC） |
| **DP-11** | **崩溃安全、原子落盘与撕裂写** | 漏调 `fsync`、原地覆写损坏、缺校验和读脏数据 | 写入期或确定性故障钩子窗口发 `SIGKILL`，或注入尾截断/翻转，重启校验 | `#46/#47` → `#63/#64/#68/#70` → `#71–#72/#76/#78` |
| **DP-12** | **内存布局、高频分配与尾延迟** | 万物装箱 cache miss、STW GC 卡顿、RC 环/手动泄漏 | 稳态高吞吐压测、`#93` 4MB Wasm 线性内存 GC、`#100` 浸泡 RSS 斜率监控 | `#05/#27–#28` → `#64` → `#71–#75` → `#82–#84/#87` → `#93/#100` |
| **DP-13** | **共享图、循环引用与增量重算** | 借用检查器画图痛苦、纯 FP 大图更新劣化、RC 环泄漏 | `$ref` 环、`#38` Tarjan SCC、`#78` Git LCA、`#80` 属性图、`#85` 电子表格 Early Cutoff、`#92/#96` | `#15` → `#38/#43` → `#78/#80` → `#85` → `#92/#96` |
| **DP-14** | **数值吞吐、浮点确定性与精度** | 解释器标量热循环过慢、`NaN`/`-0.0` 比较混乱、十进制误差 | `#09` Welford/定点数、`#74` 列式、`#82–#84` SVG/光追/FFT、`#86` 刚体物理 | `#09` → `#29/#34/#36` → `#74` → `#82–#86` |
| **DP-15** | **多模块规模与原生 ABI/FFI** | 15+ 模块循环依赖/编译耗时爆炸、C ABI 结构体对齐与回调所有权 | `#10` 首个多模块包 → `#46/#48/#50` → `#89–#90` IPC/FFI → `#94–#100` 综合集成 | `#10` → `#46/#48–#50` → `#89–#90` → `#94–#100` |

---

## 6. 范式无关规范法则与 `wypn` 黑盒验证契约

### 6.1 五条范式无关规范铁律与伪代码标准

任何挑战 `SPEC.md` 必须通过以下五项范式公平检验（覆盖命令式/系统级、OOP/托管、纯函数式/效应型、动态脚本/Lisp、Actor/消息驱动、数组/栈式/逻辑式六大范式）：

1. **只规约可观测外部行为**：仅定义 CLI 参数、标准流、文件系统状态、网络报文、退出码与资源包络；严禁规定内部 API、类继承树、可变循环、泛型、指针或特定线程模型。
2. **状态外置原则**：状态变迁仅通过流、磁盘快照或网络请求-响应观测，纯函数式语言可自然采用尾递归/状态传递/效应接口实现。
3. **“库即薄 CLI 驱动”模式**：可复用库组件（如 `utf8x`、`csvx`、`jsoncodec`、`bitpack-codec`）的内部模块 API 完全按语言自身最惯用风格设计，验收统一走薄 CLI 入口。
4. **反偶然性断言原则**：无序映射/集合使用 Canonical JSON 或排序预言机；浮点/媒体允许清晰容差；服务端统一 `--listen 127.0.0.1:0` → `READY 127.0.0.1:<port>\n`；时间逻辑优先提供可注入虚拟时钟。
5. **范式无关算法伪代码随题附带**：所有含非平凡算法或状态机的挑战，均在 `SPEC.md` 中附带清晰、无范式偏见的伪代码（不假设裸指针或 OOP 继承），让作者专注在语言表达与运行时验证上。

---

### 6.2 项目清单契约（`wypn.toml`）

参评语言项目通过一份极简的 `wypn.toml` 对接 `wypn` 评测器，严格分离**构建期**与**运行期**（编译耗时不计入单测运行时超时）：

```toml
[language]
name = "MyLang"
version = "0.2.0"
paradigm = "imperative-systems" # 仅用于报告画像，不改变任何判定规则
host_runtime = "native"         # native | vm | interpreter | wasi | platform-host

[lifecycle]
# 可选：每题在运行用例前构建一次；支持 {id}("01")、{slug}("mininl")、{build_dir}、{workdir}、{exe}
build_cmd = ["mylang", "build", "--release", "challenges/{id}-{slug}", "-o", "{build_dir}/{id}-{slug}{exe}"]
# 必填：执行黑盒入口，wypn 在其后追加 SPEC.md 定义的 argv
run_cmd = ["{build_dir}/{id}-{slug}{exe}"]
# 可选：构建产物目录，默认 ".wypn-build"
build_dir = ".wypn-build"
# 可选：基线校准命令（测量 M_base 与 T_boot）；默认以零参数、空 stdin 运行 #01，保持 #01 纯 L0
calibrate_cmd = ["{build_dir}/01-mininl{exe}"]
# 可选：项目根目录（默认配置文件所在目录）
workdir = "."
```

对于解释型 / VM 语言，可省略 `build_cmd`，并**使用 `{workdir}` 锚定入口脚本路径**：

```toml
[lifecycle]
run_cmd = ["myvm", "{workdir}/challenges/{id}-{slug}/main.my"]
```

> **沙箱目录语义**：`fs-sandbox` 用例会将被测子进程的 `cwd` 切至每用例独立的临时沙箱目录，确保挑战传入的相对路径参数在沙箱内解析；评测器仅自动解析 `run_cmd[0]`（可执行文件），因此以 `{workdir}` 作为入口脚本前缀可保证在任意沙箱目录下稳定定位源码脚本。

---

### 6.3 六种标准黑盒测试协议（Harness Modes）

全部 100 项挑战均归属以下 6 种自动化黑盒协议之一（零人工肉眼校验）：

| 模式标识 | 适用范围 | 标准交互协议 | 确定性判定机制 |
| :--- | :--- | :--- | :--- |
| **`cli-stdio`** | Stage 1–4 工具与算法组件 | `argv` + `env` + `stdin` 原始字节流 → `stdout`/`stderr` + `exit_code` | `ExactBytes` / `ExactTextLines` / `CanonicalJSON` / `NumericTol` / `StderrKV` / RFC 黄金向量 |
| **`fs-sandbox`** | Stage 1/3/5/8 文件、归档、构建与本地存储 | 每用例独立隔离临时目录，预置目录树、符号链接、坏尾文件 | 目录树哈希、退出码、子进程无残留、写盘期 `SIGKILL` 崩溃恢复校验 |
| **`net-protocol`** | Stage 6–7 & 10 网络服务端/客户端 | **唯一标准就绪契约**：服务端接受 `--listen 127.0.0.1:0`，就绪后向 `stdout` 打印 `READY 127.0.0.1:<port>\n`（flush）；客户端接受 `--server 127.0.0.1:<port>` | 1 字节滴灌、粘包、半关闭、`100+` 并发、可注入虚拟时钟、优雅停机（`SIGTERM`） |
| **`multi-node-sim`** | Stage 7 分布式系统（SWIM/CRDT/Raft/Mini-Dynamo/2PC） | 派生 $N$ 个独立进程，流量经固定种子故障注入代理路由器（含确定性崩溃点触发钩子）或 Maelstrom stdio 协议 | 确定性分区/丢包/乱序/`SIGKILL` 下验证线性一致、法定人数收敛与 2PC 恢复 |
| **`pty-interactive`** | Stage 9 交互终端应用（`#81` 模态编辑器） | 真实 POSIX PTY / Windows ConPTY（`80×24`），按键序列 + `SIGWINCH` + **DSR（`\x1b[6n`）帧同步** | 无头 VT100 虚拟终端模拟器（如 `pyte`）断言光标与单元格矩阵 + 落盘文件 |
| **`ffi-abi-fixture`** | Stage 9 原生互操作与共享内存 IPC（`#89–#90`） | **唯一标准夹具**：开源预编译 C 动态库 `libwypn_ffi_fixture.{so,dylib,dll}`（12 项标准 C ABI 契约：标量/对齐、struct、缓冲区、零泄漏计数器、纯 `void* ctx` 回调） | 目标 PL 通过原生 FFI/Host 桥接加载调用，由 `cli-stdio` 断言结果与 `active_allocs == 0` |

---

### 6.4 精简两道通过门禁与基线归一化包络

评测器 `wypn` 对每道挑战给出简洁、无歧义的 **`PASS` / `FAIL`** 裁决：

1. **基线自动校准（Per-PL Calibration）**：
   - 运行前以零参数、空 `stdin`（`< /dev/null`）执行 3 次 `calibrate_cmd`（默认 `#01`）取中位数，测得语言固有内存基线 $M_{\text{base}}(\text{PL})$ 与冷启动开销 $T_{\text{boot}}(\text{PL})$。
   - 跨平台峰值 RSS 采集：Windows 使用 Win32 Job Object（`QueryInformationJobObject` `PeakProcessMemoryUsed`，即使子进程退出仍精准捕获）；Linux/macOS 使用 `syscall.Rusage.Maxrss`。Linux amd64/arm64 通过极小静态 launcher 防止 runner 自身 RSS 污染，并计算可证明的 pre-exec 上界；若目标峰值仍不能精确区分则按保守区间判定门禁，不会把不确定性记成 PASS。见 [计量机制、区间及独立复现](./LINUX_RSS.md)。
2. **Gate 1 — 正确性门禁（必须全过）**：
   - 覆盖 `smoke`（基本主流程）、`conformance`（RFC/标准规范向量）、`adversarial`（恶意/边界输入）三类用例，100% 通过即过 Gate 1。若对抗用例在规格中声明了显式工作内存上限（如 `#24` 长度炸弹 `24 MiB`、`#27` 解压炸弹 `16 MiB`），Gate 1 同样强制执行 $M_{\text{RSS,peak}} \le M_{\text{base}} + M_{\text{working}}$ 检查。
3. **Gate 2 — 设计压力门禁（必须全过，开发期可用 `--skip-stress` 临时跳过）**：
   - **流式/工作集内存上限**：
     $$M_{\text{RSS,peak}} \le M_{\text{base}}(\text{PL}) + M_{\text{working}}(\text{Challenge})$$
     扣除语言固有运行时基线（如 BEAM/JVM ~50MB），严格限制算法工作集，杜绝全量读入与泄漏。对于往返/多步验证用例（主调用 + `act.Invoke` 二次调用），峰值内存取**全部子调用与采样重试中的最大值**，所有子调用共享同一用例硬截止时间。
   - **渐近扩展比门禁（防 $O(n^2)$ 与 ReDoS）**：运行规模 $N$ 与 $10N$ 输入，累计主调用与全部 `act.Invoke` 子调用耗时并按实际进程启动次数 $k$ 扣除冷启动基线 $k \cdot T_{\text{boot}}$，校验：
     $$\frac{T(10N) - k \cdot T_{\text{boot}}}{\max(T(N) - k \cdot T_{\text{boot}},\, 10\text{ms})} \le \rho_{\max}$$
   - **资源与超时安全**：低 FD 上限、崩溃恢复与覆盖进程退出和管道收尾的统一硬超时上限（放行正确的慢解释器，拦截死循环、孤儿管道占用与指数退化）。
4. **作者参考指标与可重放失败复现包**：
   - 每道题的实测耗时与峰值工作内存（`PeakRSS - M_base`）会记入 `report.json` 供作者自行追踪优化进展，**不设主观性能分档**。
   - 任意用例失败时，`wypn` 自动导出 `.wypn-repro/<id>-<case>/` 复现包：包含 `meta.json`（完整命令行、工作目录与退出状态、`act.Invoke` 全量 `subcalls` 轨迹、以及超限流式输入或跳过大夹具的显式说明）、`stdin.bin`（超 1 MiB 流式 `StdinGen` 保留前 64 KiB `stdin_sample.bin` + 总长度与 SHA-256）、`sandbox/`（`fs-sandbox` 初始夹具快照）、`subcall_<k>_{stdin,stdout,stderr}`、`expected.txt`、`actual.txt` 与 `stderr.txt`，支持在新目录直接重放定位。

---

### 6.5 Stage 10（#91–#100）“非强制自举”标准参考目标架构

自举（Self-Hosting）并非通用语言成熟的必要条件（Lua、CPython、Gleam、Ruby 等均未完全自举）。强行要求“用你的语言重写你自己的编译器/LSP”既无法跨语言统一黑盒测试，又对托管/脚本语言不公。

因此，Stage 10 采用**统一标准参考目标协议（Standard Reference Target Architecture）**：
1. **标准虚拟机目标 — WebAssembly 1.0 Core MVP（`#91`）**：直接采用官方 W3C Wasm Spec Testsuite 验证二进制解码、静态多态栈验证、Fuel/Trap 沙盒与 WASI 导入。
2. **标准参考源语言 — `MiniML`（`#92–#95`）**：一份固定、精巧、约 2 页 EBNF 规范的静态类型函数式参考语言（闭包、记录、ADT、Hindley-Milner 泛型推导、模块）。`#92` 类型检查器、`#93` `MiniML`→`.wasm` 优化编译器（含 4MB 线性内存堆分配与标记-清除 GC 测试）、`#94` 无损 CST 格式化与 Linter、`#95` LSP 3.17 服务器全部面向同一套 `MiniML` 规范与测试集运作。

由此，无论原生编译型语言还是托管/解释型语言，都能在同一套自动化黑盒测试下公平证明其语言工程完备性。

---

## 7. 规格书与参考实现编写检查表

- [ ] **单调宿主层**：声明的 `L0–L6` 不超过所属阶段上限，且采用君子协定表述（零反作弊说教）。
- [ ] **精确跨平台 CLI 契约**：明确子命令、参数、换行语义、退出码与 Oracle 类型，兼容 Windows / Linux / macOS。
- [ ] **附范式无关伪代码**：非平凡算法与状态机提供清晰无范式绑定的伪代码。
- [ ] **完整两道门禁矩阵**：写清 `smoke`/`conformance`/`adversarial` 与 `stress`（`M_working`、`rho_max`、`N`/`10N`）参数。 Gate 2 每一行的 Case ID 必须与注册的实际用例名完全一致，注明工作 RSS（MiB）、缩放比和硬超时（不设上限的字段不应被 Runner 隐式添加）。`go test ./internal/suites -run TestPublishedStressBoundsAll100` 自动阻止这类数值及用例 ID 的漂移；具体负载和输出语义仍须独立验证。
- [ ] **净室参考实现同步验证**：每道新落地挑战均在 `reference/go/` 下有净室参考实现（仅复用更早期 `#01..#(N-1)` 沉淀的内部包）并通过 `wypn` 两道门禁。

---

## 8. 参考资料与权威规范

- **WASI 0.2 Specifications**: <https://wasi.dev/> · <https://github.com/WebAssembly/WASI> (`wasi-cli`, `wasi-io`, `wasi-clocks`, `wasi-random`, `wasi-filesystem`, `wasi-sockets`)
- **Modern PL Stdlib Layering**: [Zig](https://ziglang.org/documentation/) · [Hare](https://harelang.org/documentation/) · [Roc](https://www.roc-lang.org/docs) · [Gleam](https://gleam.run/documentation/) · [Janet](https://janet-lang.org/docs/index.html)
- **Black-Box Evaluation & Prior Art**: [Protohackers](https://protohackers.com/) · [CodeCrafters](https://codecrafters.io/) · [The Computer Language Benchmarks Game](https://benchmarksgame-team.pages.debian.net/benchmarksgame/) · [JSONTestSuite](https://github.com/nst/JSONTestSuite) · [toml-test](https://github.com/toml-lang/toml-test)
