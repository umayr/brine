package ownerfile

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestNoACLTakesUnsupportedForNoneOnlyWhereItIs(t *testing.T) {
	const nfs, smb, fuse = unix.NFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, unix.FUSE_SUPER_MAGIC
	for name, c := range map[string]struct {
		posix, nfs4 error
		fileSystem  int64
		want        bool
	}{
		"no ACL":                    {unix.ENODATA, unix.EOPNOTSUPP, nfs, true},
		"an ACL":                    {nil, unix.EOPNOTSUPP, unix.EXT4_SUPER_MAGIC, false},
		"unreadable":                {unix.EACCES, unix.EOPNOTSUPP, unix.EXT4_SUPER_MAGIC, false},
		"ext4 with ACLs off":        {unix.EOPNOTSUPP, unix.EOPNOTSUPP, unix.EXT4_SUPER_MAGIC, true},
		"ZFS with ACLs off":         {unix.EOPNOTSUPP, unix.EOPNOTSUPP, zfsMagic, true},
		"ZFS with an NFSv4 ACL":     {unix.EOPNOTSUPP, nil, zfsMagic, false},
		"ZFS that cannot be asked":  {unix.EOPNOTSUPP, unix.EIO, zfsMagic, false},
		"NFS":                       {unix.EOPNOTSUPP, unix.EOPNOTSUPP, nfs, false},
		"SMB":                       {unix.EOPNOTSUPP, unix.EOPNOTSUPP, smb, false},
		"FUSE":                      {unix.EOPNOTSUPP, unix.EOPNOTSUPP, fuse, false},
		"an unreadable file system": {unix.EOPNOTSUPP, unix.EOPNOTSUPP, 0, false},
	} {
		attribute := func(name string) error {
			if name == "system.nfs4_acl_xdr" {
				return c.nfs4
			}
			return c.posix
		}
		if got := noACL(attribute, func() int64 { return c.fileSystem }); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestNoACLOnAFile(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !NoACL(int(f.Fd())) {
		t.Fatal("a plain file has an ACL")
	}
	if NoACL(-1) {
		t.Fatal("a closed file has none")
	}
}
