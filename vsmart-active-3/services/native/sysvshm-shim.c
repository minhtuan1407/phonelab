/*
 * LD_PRELOAD shim: System V shared memory for kernels built without SYSVIPC
 * (Android). PostgreSQL keeps its main shared memory in mmap() but always
 * creates one small SysV segment as a postmaster interlock. Each segment here
 * is a MAP_SHARED anonymous mapping. Child processes inherit it through fork,
 * which is how PostgreSQL uses it on Linux, so no cross-process lookup is needed.
 * A segment id from an earlier postmaster is unknown here and reports EINVAL,
 * which PostgreSQL treats as "not in use".
 */
#define _GNU_SOURCE
#include <errno.h>
#include <string.h>
#include <sys/ipc.h>
#include <sys/mman.h>
#include <sys/shm.h>

#define MAX_SEGMENTS 64
static struct { int used; key_t key; size_t size; void *addr; int attached; } seg[MAX_SEGMENTS];

int shmget(key_t key, size_t size, int flags)
{
    for (int i = 0; i < MAX_SEGMENTS; i++)
        if (seg[i].used && key != IPC_PRIVATE && seg[i].key == key) {
            if ((flags & IPC_CREAT) && (flags & IPC_EXCL)) { errno = EEXIST; return -1; }
            return i + 1;
        }
    if (!(flags & IPC_CREAT)) { errno = ENOENT; return -1; }
    for (int i = 0; i < MAX_SEGMENTS; i++)
        if (!seg[i].used) {
            seg[i].used = 1; seg[i].key = key; seg[i].size = size;
            seg[i].addr = NULL; seg[i].attached = 0;
            return i + 1;
        }
    errno = ENOSPC;
    return -1;
}

void *shmat(int id, const void *addr, int flags)
{
    (void)addr;
    if (id < 1 || id > MAX_SEGMENTS || !seg[id - 1].used) { errno = EINVAL; return (void *)-1; }
    if (!seg[id - 1].addr) {
        int prot = (flags & SHM_RDONLY) ? PROT_READ : PROT_READ | PROT_WRITE;
        void *p = mmap(NULL, seg[id - 1].size, prot, MAP_SHARED | MAP_ANONYMOUS, -1, 0);
        if (p == MAP_FAILED) return (void *)-1;
        seg[id - 1].addr = p;
    }
    seg[id - 1].attached++;
    return seg[id - 1].addr;
}

int shmdt(const void *addr)
{
    for (int i = 0; i < MAX_SEGMENTS; i++)
        if (seg[i].used && seg[i].addr == addr) {
            if (seg[i].attached > 0) seg[i].attached--;
            return 0;
        }
    errno = EINVAL;
    return -1;
}

int shmctl(int id, int cmd, struct shmid_ds *buf)
{
    if (id < 1 || id > MAX_SEGMENTS || !seg[id - 1].used) { errno = EINVAL; return -1; }
    switch (cmd) {
    case IPC_STAT:
        if (buf) {
            memset(buf, 0, sizeof *buf);
            buf->shm_segsz = seg[id - 1].size;
            buf->shm_nattch = seg[id - 1].attached;
            buf->shm_perm.__key = seg[id - 1].key;
            buf->shm_perm.mode = 0600;
        }
        return 0;
    case IPC_RMID:
        /* The mapping stays valid for every process that has it; forget the key. */
        seg[id - 1].key = IPC_PRIVATE;
        return 0;
    case IPC_SET:
        return 0;
    default:
        errno = EINVAL;
        return -1;
    }
}
