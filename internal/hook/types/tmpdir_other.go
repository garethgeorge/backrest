//go:build !unix

package types

import "os"

func fileDeviceID(_ os.FileInfo) (uint64, bool) {
	return 0, false
}
