#define _GNU_SOURCE
#include <errno.h>
#include <stdatomic.h>
#include <stdint.h>
#include <sys/mman.h>
#include <sys/syscall.h>
#include <unistd.h>

#ifndef MFD_CLOEXEC
#define MFD_CLOEXEC 0x0001U
#endif

/*
 * Avoid __thread TLS here: on Android Bionic, accessing __thread inside an
 * LD_PRELOAD mmap() interposer before libc TLS initialization deadlocks
 * before main(). Use raw syscalls + atomic depth guard instead.
 */
static atomic_int g_noexec_active = 0;

static void *raw_sys_mmap(void *addr, size_t length, int prot, int flags, int fd, int64_t offset) {
    long ret = syscall(SYS_mmap, addr, length, prot, flags, fd, offset);
    if (ret == -1L) {
        return MAP_FAILED;
    }
    return (void *)ret;
}

static int create_exec_memfd_copy(int src_fd, int64_t offset, size_t length) {
    int mfd = (int)syscall(SYS_memfd_create, "aicp_noexec", MFD_CLOEXEC);
    if (mfd < 0) {
        return -1;
    }

    unsigned char buf[16384];
    size_t remaining = length;
    int64_t cur_off = offset;

    while (remaining > 0) {
        size_t chunk = remaining < sizeof(buf) ? remaining : sizeof(buf);
        ssize_t nread;
        do {
            nread = pread64(src_fd, buf, chunk, (off64_t)cur_off);
        } while (nread < 0 && errno == EINTR);

        if (nread < 0) {
            /* Non-seekable FDs (ESPIPE) or unreadable descriptors cannot be copied safely. */
            close(mfd);
            return -1;
        }
        if (nread == 0) {
            if (ftruncate64(mfd, (off64_t)length) < 0) {
                close(mfd);
                return -1;
            }
            break;
        }

        size_t written_total = 0;
        while (written_total < (size_t)nread) {
            ssize_t nwritten;
            do {
                nwritten = write(mfd, buf + written_total, (size_t)nread - written_total);
            } while (nwritten < 0 && errno == EINTR);
            if (nwritten < 0) {
                close(mfd);
                return -1;
            }
            written_total += (size_t)nwritten;
        }

        cur_off += nread;
        remaining -= (size_t)nread;
    }

    return mfd;
}

static void *mmap_common(void *addr, size_t length, int prot, int flags, int fd, int64_t offset) {
    void *res = raw_sys_mmap(addr, length, prot, flags, fd, offset);
    if (res != MAP_FAILED) {
        return res;
    }
    int saved_errno = errno;
    if ((saved_errno == EPERM || saved_errno == EACCES) &&
        (prot & PROT_EXEC) &&
        fd >= 0 &&
        !(flags & MAP_ANONYMOUS) &&
        length > 0) {
        if (atomic_fetch_add_explicit(&g_noexec_active, 1, memory_order_acq_rel) == 0) {
            int mfd = create_exec_memfd_copy(fd, offset, length);
            if (mfd >= 0) {
                int mem_flags = flags;
                if (!(mem_flags & MAP_PRIVATE) && !(mem_flags & MAP_SHARED)) {
                    mem_flags |= MAP_PRIVATE;
                }
                void *mem_res = raw_sys_mmap(addr, length, prot, mem_flags, mfd, 0);
                int map_errno = errno;
                close(mfd);
                atomic_fetch_sub_explicit(&g_noexec_active, 1, memory_order_release);
                if (mem_res != MAP_FAILED) {
                    return mem_res;
                }
                errno = map_errno;
                return MAP_FAILED;
            }
        }
        atomic_fetch_sub_explicit(&g_noexec_active, 1, memory_order_release);
    }

    errno = saved_errno;
    return MAP_FAILED;
}

void *mmap(void *addr, size_t length, int prot, int flags, int fd, off_t offset) {
    return mmap_common(addr, length, prot, flags, fd, (int64_t)offset);
}

void *mmap64(void *addr, size_t length, int prot, int flags, int fd, off64_t offset) {
    return mmap_common(addr, length, prot, flags, fd, (int64_t)offset);
}
