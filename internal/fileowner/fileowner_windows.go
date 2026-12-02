//go:build windows

// Package fileowner reads a file's owner and inode where the platform has
// them; on Windows it reports neither (GitHub #672 stage 2).
package fileowner

import "os"

// UID reports no owner on Windows.
func UID(os.FileInfo) (int, bool) { return 0, false }

// Owner reports no owner on Windows.
func Owner(os.FileInfo) (int, int, bool) { return 0, 0, false }

// Inode reports no inode on Windows.
func Inode(os.FileInfo) (uint64, bool) { return 0, false }
