package ownerfile

import "golang.org/x/sys/unix"

const zfsMagic = 0x2fc12fc1

// NoACL reports whether no ACL applies to fd or is inherited by what is made in
// it, so that its mode is all there is to know. Anything uncertain is false.
func NoACL(fd int) bool {
	return noACL(func(name string) error {
		_, err := unix.Fgetxattr(fd, name, nil)
		return err
	}, func() int64 {
		var st unix.Statfs_t
		if unix.Fstatfs(fd, &st) != nil {
			return 0
		}
		return int64(st.Type)
	})
}

func noACL(attribute func(name string) error, fileSystem func() int64) bool {
	for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		switch attribute(name) {
		case unix.ENODATA:
		case unix.EOPNOTSUPP:
			// POSIX ACLs are off. That is an answer only where this kernel alone
			// decides on access: an NFS or SMB server, or a FUSE program, may
			// keep ACLs of its own.
			switch fileSystem() {
			case unix.EXT4_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC:
			case zfsMagic:
				// TrueNAS keeps NFSv4 ACLs on ZFS instead.
				if err := attribute("system.nfs4_acl_xdr"); err != unix.ENODATA && err != unix.EOPNOTSUPP {
					return false
				}
			default:
				return false
			}
		default:
			return false
		}
	}
	return true
}
