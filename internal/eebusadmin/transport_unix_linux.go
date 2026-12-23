package eebusadmin

import "golang.org/x/sys/unix"

type adminSocketHold struct {
	descriptor int
	first      unix.Stat_t
}

func holdAdminSocket(directory *adminDirectory) (adminSocketHold, error) {
	descriptor, err := unix.Openat(directory.fd, adminSocketName, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return adminSocketHold{}, err
	}
	hold := adminSocketHold{descriptor: descriptor}
	if err := unix.Fstat(descriptor, &hold.first); err != nil {
		_ = unix.Close(descriptor)
		return adminSocketHold{}, err
	}
	return hold, nil
}

func (hold adminSocketHold) unchanged(current unix.Stat_t) bool {
	return adminIdentity(current).equal(adminIdentity(hold.first)) && current.Ctim == hold.first.Ctim
}

func (hold adminSocketHold) release() error {
	return unix.Close(hold.descriptor)
}
