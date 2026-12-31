package jsonfile

import (
	"encoding/json"
	"path/filepath"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/osutil"
)

// Save writes v to path as indented JSON, atomically, for the owner alone,
// making the directory when it is not there yet.
func Save(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := datadir.EnsureDir(filepath.Dir(path)); err != nil {
		return err
	}
	return osutil.WriteFileAtomic(path, data, 0o600)
}
