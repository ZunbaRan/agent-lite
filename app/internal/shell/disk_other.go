//go:build !darwin && !linux

package shell

func diskVolumeUsage(string) (total, free uint64, ok bool) {
	return 0, 0, false
}
