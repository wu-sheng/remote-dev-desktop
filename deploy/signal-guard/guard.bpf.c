#include <linux/bpf.h>
#include <linux/errno.h>
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>
#include <bpf/bpf_core_read.h>

struct kernfs_node {
    struct kernfs_node *__parent;
    struct kernfs_node *parent;
    const char *name;
};
struct cgroup { int level; struct kernfs_node *kn; };
struct css_set { struct cgroup *dfl_cgrp; };
struct task_struct { struct css_set *cgroups; int tgid; };
struct kernel_siginfo;
struct cred;

static __always_inline struct kernfs_node *up(struct kernfs_node *n)
{
    if (bpf_core_field_exists(n->__parent))
        return BPF_CORE_READ(n, __parent);
    return BPF_CORE_READ(n, parent);
}

// Read one extra byte to reject longer names sharing a prefix.
#define NAMED(node, literal) ({ \
    char buf[sizeof(literal) + 1] = {}; \
    long len = bpf_probe_read_kernel_str(buf, sizeof(buf), BPF_CORE_READ(node, name)); \
    len == sizeof(literal) && __builtin_memcmp(buf, literal, sizeof(literal)) == 0; \
})

static __always_inline int manager(struct cgroup *cg)
{
    if (BPF_CORE_READ(cg, level) != 4) return 0;
    struct kernfs_node *n = BPF_CORE_READ(cg, kn);
    return NAMED(n, "init.scope") && NAMED(up(n), "user@1001.service");
}

static __always_inline int protected_target(struct cgroup *cg)
{
    int level = BPF_CORE_READ(cg, level);
#ifndef PROBE_ONLY
    if (level == 4) return manager(cg);
#endif
    if (level != 5) return 0;
    struct kernfs_node *unit = BPF_CORE_READ(cg, kn);
    struct kernfs_node *slice = up(unit);
    if (!NAMED(up(slice), "user@1001.service")) return 0;
#ifdef PROBE_ONLY
    return NAMED(slice, "rddtests.slice") && NAMED(unit, "rdd-signal-probe.service");
#else
    return NAMED(slice, "rddfront.slice") ||
           (NAMED(slice, "session.slice") && NAMED(unit, "dbus.service"));
#endif
}

SEC("lsm/task_kill")
int BPF_PROG(rdd_signals, struct task_struct *dst, struct kernel_siginfo *info,
             int sig, const struct cred *cred, int previous)
{
    if (previous || !sig || (__u32)bpf_get_current_uid_gid() == 0) return previous;
    if ((unsigned long)info == 1) return 0; // SEND_SIG_PRIV from the kernel
    struct task_struct *src = bpf_get_current_task_btf();
    if (BPF_CORE_READ(src, tgid) == BPF_CORE_READ(dst, tgid)) return 0;
    struct cgroup *to = BPF_CORE_READ(dst, cgroups, dfl_cgrp);
    struct cgroup *from = BPF_CORE_READ(src, cgroups, dfl_cgrp);
    if (from == to || !protected_target(to) || manager(from)) return 0;
    return -EPERM;
}
char LICENSE[] SEC("license") = "GPL";
