package jobs

import "os"

func currentHostBootID() (string, error) {
	value, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	return parseHostBootID(value)
}
