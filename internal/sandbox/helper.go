package sandbox

import "os"

// WriteHelper installs a nonsecret executable into a fresh, caller-owned private
// root. Chmod is explicit: creation modes alone are filtered by the parent's
// umask, but the helper must execute after dropping to UID65534. Existing paths
// are rejected so this cannot chmod an unrelated file or follow a symlink.
func WriteHelper(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err = file.Chmod(0555); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
