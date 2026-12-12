//go:build !windows

package wadalign

import "os"

func fileTimes(st os.FileInfo) [2]int64 {
	return [2]int64{st.ModTime().UnixNano(), st.ModTime().UnixNano()}
}
