package platform

import (
	"errors"
	"path/filepath"
	"syscall"
)

// OtherS3AppAttr is the extended attribute on the directory of a share that
// the NAS vendor's own S3 app serves.
const OtherS3AppAttr = "user.swift.account_conf"

// ServedByOtherS3App reports whether dir is, or is inside, a share that the
// NAS vendor's own S3 app serves. Such a share carries OtherS3AppAttr on its
// directory. Two servers on the same files would each see the other's
// leftovers, so such a share is not served.
//
// user.swift.metadata is no sign: that app writes it on almost every share
// and on some folders in them.
func ServedByOtherS3App(dir string) (bool, error) {
	for {
		_, err := syscall.Getxattr(dir, OtherS3AppAttr, nil)
		if err == nil {
			return true, nil
		}
		// ENODATA: no such attribute. ENOTSUP: a filesystem without extended attributes.
		if !errors.Is(err, syscall.ENODATA) && !errors.Is(err, syscall.ENOTSUP) {
			return false, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false, nil
		}
		dir = parent
	}
}
