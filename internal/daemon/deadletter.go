package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

type DeadLetter struct {
	root string
	mu   sync.Mutex
}

func NewDeadLetter(root string) *DeadLetter {
	_ = os.MkdirAll(root, 0o755)
	return &DeadLetter{root: root}
}

func (d *DeadLetter) Write(runID uuid.UUID, mr protocol.MessageReport) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	dir := filepath.Join(d.root, runID.String())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, padSeq(mr.Seq)+".json")
	b, _ := json.Marshal(mr)
	return os.WriteFile(path, b, 0o600)
}

type SendFn func(ctx context.Context, runID uuid.UUID, mr protocol.MessageReport) error

func (d *DeadLetter) Replay(ctx context.Context, fn SendFn) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	entries, err := os.ReadDir(d.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		runID, err := uuid.Parse(e.Name())
		if err != nil {
			continue
		}
		runDir := filepath.Join(d.root, e.Name())
		files, _ := os.ReadDir(runDir)
		sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })
		for _, f := range files {
			p := filepath.Join(runDir, f.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var mr protocol.MessageReport
			if err := json.Unmarshal(b, &mr); err != nil {
				_ = os.Remove(p)
				continue
			}
			if err := fn(ctx, runID, mr); err != nil {
				log.Printf("dead-letter replay run=%s seq=%d permanently dropping: %v", runID, mr.Seq, err)
			}
			_ = os.Remove(p)
		}
		_ = os.Remove(runDir)
	}
	return nil
}

func (d *DeadLetter) ListAll() ([]string, error) {
	var out []string
	_ = filepath.Walk(d.root, func(path string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() && strings.HasSuffix(path, ".json") {
			out = append(out, path)
		}
		return nil
	})
	return out, nil
}

func padSeq(seq int) string {
	s := strconv.Itoa(seq)
	for len(s) < 10 {
		s = "0" + s
	}
	return s
}
