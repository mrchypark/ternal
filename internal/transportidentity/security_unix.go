//go:build !windows

package transportidentity

import (
	"errors"
	"os"
)

func checkPrivateFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return errors.New("private key must be a regular file inaccessible to group and others")
	}
	return nil
}

func createKeyTemp(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".pigeons-key-*")
}

func openKey(path string) (*os.File, error) {
	return os.Open(path)
}
