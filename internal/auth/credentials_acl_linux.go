package auth

import "github.com/umayr/brine/internal/ownerfile"

func credentialACLSafe(fd int) bool { return ownerfile.NoACL(fd) }
