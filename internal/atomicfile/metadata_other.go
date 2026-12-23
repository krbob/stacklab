//go:build !linux && !darwin

package atomicfile

import "os"

type platformMetadata struct{}

func snapshotPlatformMetadata(metadataSource, os.FileInfo) (platformMetadata, error) {
	return platformMetadata{}, nil
}

func applyPlatformMetadata(*os.File, platformMetadata, ownerGroupPolicy) error {
	return nil
}
