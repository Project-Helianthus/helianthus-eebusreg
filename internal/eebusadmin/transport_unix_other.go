//go:build darwin

package eebusadmin

import "golang.org/x/sys/unix"

type adminSocketHold struct {
	first unix.Stat_t
}

func holdAdminSocket(directory *adminDirectory) (adminSocketHold, error) {
	var hold adminSocketHold
	err := directory.stat(directory.fd, adminSocketName, &hold.first, unix.AT_SYMLINK_NOFOLLOW)
	return hold, err
}

func (hold adminSocketHold) unchanged(current unix.Stat_t) bool {
	return adminIdentity(current).equal(adminIdentity(hold.first))
}

func (adminSocketHold) release() error { return nil }
