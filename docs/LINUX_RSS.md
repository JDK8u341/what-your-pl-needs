# Linux：怎样解读 WYPN 的峰值内存

Linux runner 报告的是内核 `wait4(2)` 返回的 `ru_maxrss`，单位由 KiB 转换成字节。它是**整个子进程生命周期**的高水位，并非只统计运行目标可执行文件的那段时间：Linux 在 `exec` 替换地址空间时，也会将原地址空间的高水位记入同一进程的统计。参见 [Linux 内核的 `exec_mmap`](https://github.com/torvalds/linux/blob/v6.14/fs/exec.c#L1006-L1012)。

这会双向影响 `M_base + M_working` 的判断。例如启动空程序和真正多用 28 MiB 的程序时，重型父进程可能令两次读数一样；反过来，runner 在校准后创建大夹具，原本合规的子程序也可能被判超限。**不要用一次 RSS-only 的 PASS/FAIL 作为该实现实际内存占用的独立证据。** 本限制不改变挑战内存预算，也不代表其他功能、超时或输出断言失效。

可在 Linux 上用 Python 标准库进行独立验证。下面两次启动的是同一条命令，只增大父进程的常驻内存；对比目标的 `VmHWM` 与父进程收到的 `ru_maxrss`：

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

定时读取 `/proc/<pid>/status` 不能替代精确峰值：短命进程可能在首次取样前就退出。问题修复前，应保留现有内存断言并明确区分“功能通过”与“峰值可被独立证实”。
