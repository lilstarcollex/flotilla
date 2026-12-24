//go:build linux && (amd64 || arm64)

package main

import (
	"fmt"
	"net"
	"os"
	"syscall"
	"unsafe"
)

// Attach only to an existing, administratively configured IFF_TUN device.
func openTun(name string) (*os.File, error) {
	iface, e := net.InterfaceByName(name)
	if e != nil {
		return nil, e
	}
	if iface.MTU != mtu || iface.Flags&net.FlagUp == 0 {
		return nil, fmt.Errorf("%s must be up with MTU %d", name, mtu)
	}
	fd, e := syscall.Open("/dev/net/tun", syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	var ifr struct {
		Name     [16]byte
		Flags    uint16
		Reserved [22]byte
	}
	copy(ifr.Name[:], name)
	ifr.Flags = syscall.IFF_TUN | syscall.IFF_NO_PI
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TUNSETIFF, uintptr(unsafe.Pointer(&ifr)))
	if errno != 0 {
		syscall.Close(fd)
		return nil, errno
	}
	return os.NewFile(uintptr(fd), name), nil
}
