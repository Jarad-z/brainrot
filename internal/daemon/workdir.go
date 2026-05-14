package daemon

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

func (d *Daemon) prepareWorkdir(runID, taskCardID uuid.UUID) (string, error) {
	cardShort := taskCardID.String()[:8]
	runShort := runID.String()[:8]
	wd := filepath.Join(d.Cfg.WorkdirRoot, cardShort, runShort, "workdir")
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(wd, "inputs"), 0o755); err != nil {
		return "", err
	}
	return wd, nil
}

// scanNewFiles returns all regular files in workdir except those under inputs/.
func (d *Daemon) scanNewFiles(workdir string) ([]string, error) {
	var out []string
	err := filepath.Walk(workdir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(workdir, path)
		if strings.HasPrefix(rel, "inputs"+string(os.PathSeparator)) || rel == "inputs" {
			return nil
		}
		if info.Mode().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}
