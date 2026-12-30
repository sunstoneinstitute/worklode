"""Run a program that cannot take disk space without writing to it:

    noprealloc.py <program> [<argument>...]

The runner looks at the host's free space every second and ends sandboxes before
the disk is full. That works against writing, which takes time. But one
fallocate(2) takes gigabytes in a millisecond, so this refuses it, and the older
ioctls that do the same, with EOPNOTSUPP. That is what file systems without it
answer, so programs know it and write zeros instead.

It is a seccomp filter on top of Docker's. All children inherit it, and nothing
can take it off again.
"""

import ctypes
import os
import platform
import struct
import sys

# The architecture as seccomp names it, and the numbers of fallocate and ioctl.
ARCH, FALLOCATE, IOCTL = {
    "x86_64": (0xC000003E, 285, 16),
    "aarch64": (0xC00000B7, 47, 29),
}[platform.machine()]
IO_URING_SETUP = 425  # it has a fallocate of its own; Docker's filter refuses it too
RESERVE = 0x40305828, 0x4030582A, 0x40305839  # FS_IOC_RESVSP, _RESVSP64, _ZERO_RANGE

LOAD, EQUAL, AT_LEAST, RETURN = 0x20, 0x15, 0x35, 0x06
ALLOW, ERRNO = 0x7FFF0000, 0x00050000
EOPNOTSUPP, ENOSYS = 95, 38

# (operation, value, where to go when true, and when false). The names are the
# last two or three lines; None is the next line.
program = [
    (LOAD, 4, None, None),  # the architecture
    (EQUAL, ARCH, None, "absent"),  # a 32-bit call has other numbers
    (LOAD, 0, None, None),  # the call
    (AT_LEAST, 0x40000000, "absent", None),  # so has one of x32
    (EQUAL, IO_URING_SETUP, "absent", None),
    (EQUAL, FALLOCATE, "refuse", None),
    (EQUAL, IOCTL, None, "allow"),
    (LOAD, 24, None, None),  # what the ioctl is about: the low half of its second argument
    *((EQUAL, request, "refuse", None) for request in RESERVE),
    (RETURN, ALLOW, None, None),
    (RETURN, ERRNO | EOPNOTSUPP, None, None),
    (RETURN, ERRNO | ENOSYS, None, None),
]
names = {"allow": len(program) - 3, "refuse": len(program) - 2, "absent": len(program) - 1}


def jump(here, to):
    return 0 if to is None else names[to] - here - 1


code = b"".join(
    struct.pack("=HBBI", op, jump(i, yes), jump(i, no), value) for i, (op, value, yes, no) in enumerate(program)
)


class Filter(ctypes.Structure):
    _fields_ = [("length", ctypes.c_ushort), ("code", ctypes.c_char_p)]


libc = ctypes.CDLL(None, use_errno=True)
PR_SET_NO_NEW_PRIVS, PR_SET_SECCOMP, SECCOMP_MODE_FILTER = 38, 22, 2
if (
    libc.prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0
    or libc.prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, ctypes.byref(Filter(len(program), code)), 0, 0) != 0
):
    sys.exit("noprealloc: " + os.strerror(ctypes.get_errno()))
os.execvp(sys.argv[1], sys.argv[1:])
