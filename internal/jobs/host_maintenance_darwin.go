package jobs

import "golang.org/x/sys/unix"

func currentHostBootID() (string, error) {
	value, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", err
	}
	return parseHostBootID([]byte(value + "\n"))
}
