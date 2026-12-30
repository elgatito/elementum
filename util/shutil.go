package util

import (
	"io"
	"os"
)

// CopyFile copies a file and makes sure that it is written to the disk. A dst that is there is replaced, and removed again if
// the copy fails. stop is asked all the time, its error ends the copy.
func CopyFile(src, dst string, stop func() error) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	defer func() {
		// A full disk or a lost network share may be reported only here or by Sync
		if errClose := out.Close(); err == nil {
			err = errClose
		}
		if err != nil {
			os.Remove(dst)
		}
	}()

	for {
		if err := stop(); err != nil {
			return err
		}
		if _, err := io.CopyN(out, in, 4<<20); err == io.EOF {
			return out.Sync()
		} else if err != nil {
			return err
		}
	}
}
