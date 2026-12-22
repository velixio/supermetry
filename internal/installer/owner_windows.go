package installer

import "os"

// copyOwner does nothing: a new file inherits the access list of its folder.
func copyOwner(*os.File, os.FileInfo) error { return nil }
