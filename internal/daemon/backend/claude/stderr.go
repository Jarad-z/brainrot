package claude

import (
	"io"
	"sync"
)

type StderrTail struct {
	mu  sync.Mutex
	buf []byte
	cap int
}

func NewStderrTail(cap int) *StderrTail { return &StderrTail{cap: cap} }

func (t *StderrTail) ReadFrom(r io.Reader) {
	chunk := make([]byte, 4096)
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			t.mu.Lock()
			t.buf = append(t.buf, chunk[:n]...)
			if len(t.buf) > t.cap {
				t.buf = t.buf[len(t.buf)-t.cap:]
			}
			t.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (t *StderrTail) Snapshot() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
