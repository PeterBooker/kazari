//go:build !unix

package backup

// syncDir does nothing: Windows cannot open a directory to flush it, and NTFS
// journals its entries.
func syncDir(string) error { return nil }
