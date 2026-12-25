//go:build !windows

package server

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"syscall"
)

// closeDataToOtherUsers takes back the access that earlier versions gave every
// user of the machine to the databases and the folder of message files. The
// files in that folder keep their permissions, however many there are, since a
// closed folder can't be entered any more. Somebody who already has some of the
// data open keeps that access. What can't be changed, such as a folder another
// user owns, is logged and doesn't stop Gofer.
//
// It must not be used on a database that is open in this process: closing the
// file here would release SQLite's locks on it.
func closeDataToOtherUsers(paths ...string) {
	for _, path := range paths {
		for _, name := range []string{path, path + "-wal", path + "-shm"} {
			if err := closeToOtherUsers(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				// Quoted: other users may have named parts of both.
				log.Printf("WARNING: other users of this machine may be able to read %q: %q", name, err)
			}
		}
	}
}

// closeToOtherUsers closes path. Where path or the folder right above it is
// closed to other users already, whoever it belongs to, it is left as it is: an
// administrator may have let a group in. Folders further up are not looked at.
//
// A link is not followed. In a folder others can write to, such as /tmp,
// somebody else may have made it to have another file or folder closed.
func closeToOtherUsers(path string) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	for _, name := range []string{filepath.Dir(target), target} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm()&0007 == 0 {
			return err
		}
	}
	// Changed through the open file, so nobody can put something else in its
	// place meanwhile. A pipe is not waited for.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("it is a link, and %s was left as it is", target)
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	return file.Chmod(info.Mode() &^ 0077)
}
