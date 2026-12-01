//go:build !unix

package authstore

import "os"

func lockFile(_ *os.File) error { return nil }
func unlockFile(_ *os.File)     {}
