# Linux runner 峰值内存计量

## 为什么不能直接对子进程使用 wait4

Linux `wait4(2)` 的 `ru_maxrss` 是内核高水位（KiB），不是只统计最后一次 `exec` 后的镜像。在 [Linux 内核的 `exec_mmap`](https://github.com/torvalds/linux/blob/v6.14/fs/exec.c#L1006-L1012) 中，旧地址空间的高水位也会记入进程统计。原版 runner 在执行大夹具后，启动下一进程时会把自己的高水位传给它。因此结果既可能误判超限，也可能把真实增量掩盖掉。

可在 Linux 上用 Python 标准库独立复现原问题（不需要 WYPN）：

```python
import os

for mib in (0, 64):
    pad = bytearray(mib * 1024 * 1024)
    for i in range(0, len(pad), os.sysconf("SC_PAGE_SIZE")):
        pad[i] = 1
    pid = os.fork()
    if pid == 0:
        os.execl("/bin/sh", "sh", "-c", "grep VmHWM /proc/$$/status; :")
    _, status, usage = os.wait4(pid, 0)
    assert os.waitstatus_to_exitcode(status) == 0
    print(f"parent buffer={mib} MiB; child wait4={usage.ru_maxrss} KiB", flush=True)
```

## 新的 bounded launcher（Linux amd64 / arm64）

runner 通过内嵌的 1–2 KiB freestanding 静态 ELF 启动 SUT，而不是直接启动 SUT。该 ELF 不加载 libc、不分配堆、不创建线程。它预触固定栈空间，然后读取 **自身的 `statm` 首字段（已映射的虚拟地址空间总页数）**，乘以内核提供的页大小，得到真正的 pre-exec RSS 上界 U，而不是轮询 SUT 的 RSS。

- 读取 VAS 后，native stub 只使用固定栈帧和 `clone/getpid/setpgid/setsid/ioctl/write/execve/exit` 系统调用，不增加映射。预触的 64 KiB 栈大于该路径所有栈帧，避免测量后自动扩栈。新 fork 的旧镜像映射只能等于或少于这个地址空间；其中的驻留页数不能超过映射页数。最大允许 U 为 8 MiB，超限时显式拒绝启动，不悄悄给一个错误指标。
- `clone(CLONE_PARENT | CLONE_VFORK | SIGCHLD)` 在新的独立地址空间中创建目标进程。SUT 是 runner 的直接子进程，其 PID、退出码、进程组、会话和原编译/运行 cwd、环境、argv、stdin/stdout/stderr 都保留；在 pipe 模式设置 SUT 自己为进程组首领，在 PTY 模式由 SUT 自己建立 session 和 controlling terminal。helper 经独立 CLOEXEC 管道报告 PID、VAS 上界和 exec 错误，runner 直接等待 SUT 并读取其 wait4 统计，而不是等待 helper 并误用 helper 的 RSS。取消或启动失败时回收已创建的目标；不依赖目标输出报告自身资源。
- 任何后续属于 SUT 的 exec 或已由 SUT 等待的子进程仍按原 Linux wait4 高水位语义统计，不将多个节点的峰值相加。本机制证明的是 **内核 RSS 统计量** 的归属和区间，不宣称 Linux RSS 本身是精确的硬件页计数。
- 短命程序无需被外部采样命中：内核 wait4 保留最终高水位。

写入 ELF 使用私有 memfd，若不可用则尝试私有、打开后解除目录链接的临时文件；不会向 SUT 的环境注入变量、调用外部解释器或要求运行时 C 工具链。Linux 内核必须允许 `clone(CLONE_PARENT|CLONE_VFORK)`、`/proc/self/statm` 与 `/proc/self/fd`；若沙箱禁止相关系统调用或执行两种承载 ELF 的方式，启动明确报错。在其它 Linux 架构上保持直接执行，但报告方法为 `linux-direct-wait4-uncertain` 并用保守区间计量，不能虚构精确峰值；Windows/macOS 原计量方式不变。

### 区间与资格判定

设 wait4 返回的 RSS 为 m（字节），目标真实的内核统计量为 S。只要 `m > U`，pre-exec 镜像不可能贡献 m，故 S=m；否则只能保证 S∈[0,m]。对一个用例的多个调用取各峰值上下界的最大值，校准三次分别取上下界中位数；对自定义协议/PTY/多节点用例使用所有参与调用报告的最大 U 保守判断所汇总的峰值。

令目标峰值区间为 [sL,sU]，校准区间为 [bL,bU]，工作内存预算为 W，则工作内存区间为 [max(0,sL−bU), max(0,sU−bL)]。

- 上界 ≤ W：通过。
- 下界 > W：真实超限。
- 其它：`RSS measurement indeterminate`，该门禁不合格（不会记为 PASS），但不能称为已证明的实现超限。

JSON 报告保留原 `peak_rss_bytes`、`m_base_bytes`、`working_rss_bytes` 上界字段；存在不确定性时另给相应 `*_lower_bytes`，等值时省略（即单点区间）。重叠门禁具有 `rss_indeterminate: true`。终端中 `<=` 表示工作 RSS 上界而非精确值。原内存预算与 scaling ratio 规则没有放宽。

### 构建与复查

源码和生成的两种 ELF 位于 [runner/internal/harness/rsslauncher](../runner/internal/harness/rsslauncher)。生成使用 Zig 0.15.2 的 Clang/LLD：

```sh
ZIG=zig sh runner/internal/harness/rsslauncher/generate.sh
```

生成物 SHA-256：
- amd64: `3bf48bddbfd739d9f60cdda6491954cdc20135970a35f6069490cccad00f29b2`
- arm64: `4e423a38b4d0e0bee91ba4ae3a3fbc6b1eeedd32a1600c5029fb380159e2a13a`

正常构建 runner 只需要 Go，生成过程仅用于修改/复核 native stub 时。生成物不包含第三方库；不存在运行时下载。原生 Linux amd64 测试覆盖 +96 MiB runner 堆前后、短命 +28 MiB 目标分配、普通/managed/PTY 的父进程及进程组/会话、exec 失败和真实退出状态；arm64 launcher 目前完成跨目标生成与 runner 交叉构建，尚无本机 arm64 运行验证。可用 `go test ./internal/harness -run 'TestLinuxRSS|TestRSSQualification'` 复验（在 runner 目录）。
