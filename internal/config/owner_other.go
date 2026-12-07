//go:build !unix

package config

import "os"

// shortcut: no owner check off unix, add one when a Windows build ships.
func ownedAndPrivate(fi os.FileInfo) bool { return fi.Mode().Perm()&0o022 == 0 }
