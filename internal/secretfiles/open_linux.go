package secretfiles

import "golang.org/x/sys/unix"

// O_PATH traverses directories that grant search but not read permission.
const searchFlags = unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC
