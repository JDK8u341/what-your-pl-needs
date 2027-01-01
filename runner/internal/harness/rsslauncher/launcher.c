/*
 * WYPN Linux RSS launcher. Freestanding: no libc, allocator, threads, or
 * dynamic loader. Build from generate.sh; do not write to SUT stdio.
 *
 * Initial fds: 0/1/2 are the SUT stdio, 3 is the launch handshake,
 * 4 is the launcher's own executable. A normal fork with CLONE_PARENT
 * makes the SUT a direct child of the original runner; CLONE_VFORK
 * waits only for its exec/exit, not its workload.
 */
typedef unsigned long U;
typedef signed long I;
#define CLONE_PARENT 0x8000
#define CLONE_VFORK  0x4000
#define SIGCHLD 17
#define F_SETFD 2
#define FD_CLOEXEC 1
#define TIOCSCTTY 0x540E
#define AT_PAGESZ 6
/* The runner uses this same conservative ceiling for custom workload
 * aggregation. The launcher reports an usually much tighter bound. */
#define MAX_PREEXEC_VAS (8UL * 1024 * 1024)
#if defined(__x86_64__)
#define NR_READ 0
#define NR_WRITE 1
#define NR_CLOSE 3
#define NR_IOCTL 16
#define NR_CLONE 56
#define NR_EXECVE 59
#define NR_EXIT 60
#define NR_FCNTL 72
#define NR_GETPID 39
#define NR_SETPGID 109
#define NR_SETSID 112
#define NR_OPENAT 257
static inline I sc(I n, I a, I b, I c, I d, I e, I f) {
    register I r10 __asm__("r10") = d;
    register I r8 __asm__("r8") = e;
    register I r9 __asm__("r9") = f;
    I result;
    __asm__ volatile("syscall" : "=a"(result) : "a"(n), "D"(a), "S"(b), "d"(c), "r"(r10), "r"(r8), "r"(r9) : "rcx","r11","memory");
    return result;
}
__asm__(".text\n.global _start\n_start:\n mov %rsp,%rdi\n and $-16,%rsp\n call entry\n ud2");
#elif defined(__aarch64__)
#define NR_READ 63
#define NR_WRITE 64
#define NR_CLOSE 57
#define NR_IOCTL 29
#define NR_CLONE 220
#define NR_EXECVE 221
#define NR_EXIT 93
#define NR_FCNTL 25
#define NR_GETPID 172
#define NR_SETPGID 154
#define NR_SETSID 157
#define NR_OPENAT 56
static inline I sc(I n, I a, I b, I c, I d, I e, I f) {
    register I x8 __asm__("x8")=n;
    register I x0 __asm__("x0")=a;
    register I x1 __asm__("x1")=b;
    register I x2 __asm__("x2")=c;
    register I x3 __asm__("x3")=d;
    register I x4 __asm__("x4")=e;
    register I x5 __asm__("x5")=f;
    __asm__ volatile("svc #0" : "+r"(x0) : "r"(x8),"r"(x1),"r"(x2),"r"(x3),"r"(x4),"r"(x5) : "memory");
    return x0;
}
__asm__(".text\n.global _start\n_start:\n mov x0,sp\n bl entry\n brk #0");
#else
#error unsupported Linux architecture
#endif

static inline I call(I n,I a,I b,I c) {return sc(n,a,b,c,0,0,0);}
__attribute__((noreturn)) static void quit(I status) {
    call(NR_EXIT,status,0,0);
    __builtin_unreachable();
}

/* Exactly one writer at a time (vfork parent suspended), fixed records < PIPE_BUF.
 * type 1: child pid and verified pre-exec VAS bound
 * type 2: SUT/setup exec failure errno
 * type 3: launcher failure errno
 * type 4: launcher clone result (same pid as type 1)
 */
static void send_event(U type,U value,U bound) {
    U event[3]={type,value,bound};
    I n;
    do { n=call(NR_WRITE,3,(I)event,sizeof event); } while(n==-4);
    if (n!=(I)sizeof event) quit(125);
}
__attribute__((noreturn)) static void fail(I e,U type) {
    send_event(type,(U)(e<0?-e:e),0);
    quit(125);
}

/* The complete post-read path below uses only fixed stack frames and syscalls
 * (no mmap, mprotect, brk, allocation, recursive calls). Touch a generously
 * larger stack range first, so that normal stack growth afterwards cannot
 * extend the measured VAS. The fork copies those VMAs or fewer; the stub
 * does not share address space with any other thread. Thus /proc/self/statm
 * 'size' bounds the pre-exec RSS, even for a child that exits immediately. */
__attribute__((noinline)) static void reserve_stack(void) {
    volatile char pad[65536];
    for (U i=0; i<sizeof pad; i+=1024) pad[i]=0;
    pad[sizeof pad-1]=0;
}
static U vas_bound(U page_size) {
    char buf[128];
    I fd=call(NR_OPENAT,-100,(I)"/proc/self/statm",0);
    if (fd<0) fail(fd,3);
    I n=call(NR_READ,fd,(I)buf,sizeof buf);
    call(NR_CLOSE,fd,0,0);
    if (n<=0) fail(n?n:-5,3);
    U pages=0; I i=0;
    for (;i<n && buf[i]>='0' && buf[i]<='9';i++) {
        if (pages>MAX_PREEXEC_VAS/page_size) fail(7,3);
        pages=10*pages+(U)(buf[i]-'0');
    }
    if (!pages || i==n || buf[i]!=' ' || pages>MAX_PREEXEC_VAS/page_size) fail(7,3);
    return pages*page_size;
}

__attribute__((used,noreturn)) void entry(U *sp) {
    U argc=*sp;
    char **argv=(char **)(sp+1);
    char **envp=argv+argc+1;
    if (argc<3) fail(22,3);
    U *aux=(U *)envp;
    while (*aux) aux++;
    aux++;
    U page_size=0;
    for (;aux[0];aux+=2) if(aux[0]==AT_PAGESZ) page_size=aux[1];
    if(!page_size || page_size>65536) fail(22,3);
    int pty=(argv[1][0]=='t' && argv[1][1]==0);
    I r=call(NR_FCNTL,3,F_SETFD,FD_CLOEXEC);
    if(r<0) fail(r,3);
    call(NR_CLOSE,4,0,0);

    reserve_stack();
    U bound=vas_bound(page_size);
    I pid=sc(NR_CLONE,CLONE_PARENT|CLONE_VFORK|SIGCHLD,0,0,0,0,0);
    if (pid<0) fail(pid,3);
    if (pid>0) {
        send_event(4,(U)pid,bound);
        quit(0);
    }
    I me=call(NR_GETPID,0,0,0);
    send_event(1,(U)me,bound);
    if(pty) {
        r=call(NR_SETSID,0,0,0);
        if(r<0) fail(r,2);
        r=call(NR_IOCTL,0,TIOCSCTTY,0);
    } else {
        r=call(NR_SETPGID,0,0,0);
    }
    if(r<0) fail(r,2);
    r=call(NR_EXECVE,(I)argv[2],(I)(argv+2),(I)envp);
    fail(r,2);
}
