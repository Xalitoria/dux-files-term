package terminal

import (
	"io"
	"sync"
)

const (
	maxWriteQueueBytes = 4 << 20
	maxRetainedChunks  = 64
)

// Decouples the emulator's input pipe from the pty so a shell that stops reading never stalls output parsing.
type writeQueue struct {
	out    io.Writer
	mu     sync.Mutex
	ready  *sync.Cond
	chunks [][]byte
	bytes  int
	closed bool
}

func newWriteQueue(out io.Writer) *writeQueue {
	q := &writeQueue{out: out}
	q.ready = sync.NewCond(&q.mu)
	return q
}

func (q *writeQueue) canAccept(n int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.closed && n <= maxWriteQueueBytes && q.bytes <= maxWriteQueueBytes-n
}

func (q *writeQueue) push(chunk []byte) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || len(chunk) > maxWriteQueueBytes || q.bytes > maxWriteQueueBytes-len(chunk) {
		return false
	}
	q.chunks = append(q.chunks, chunk)
	q.bytes += len(chunk)
	q.ready.Signal()
	return true
}

func (q *writeQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.chunks = nil
	q.bytes = 0
	q.ready.Signal()
}

func (q *writeQueue) run() {
	for {
		q.mu.Lock()
		for len(q.chunks) == 0 && !q.closed {
			q.ready.Wait()
		}
		if q.closed {
			q.mu.Unlock()
			return
		}
		chunk := q.chunks[0]
		q.chunks[0] = nil
		q.chunks = q.chunks[1:]
		q.bytes -= len(chunk)
		if len(q.chunks) == 0 {
			if cap(q.chunks) > maxRetainedChunks {
				q.chunks = nil
			} else {
				q.chunks = q.chunks[:0]
			}
		}
		q.mu.Unlock()
		if _, err := q.out.Write(chunk); err != nil {
			q.close()
			return
		}
	}
}
